import {
  dependsOn,
  type Evidence,
  type FixtureInput,
  judgeMain,
  planBlock,
  type Scenario,
  sameDocument,
  successful,
  taskRef,
} from "./lib/judge-evidence";

const key = "inventory-builder";
const role = "inventory-checker";
const inventory =
  "Write runs/{{ISSUE}}/inventory.txt with exactly two lines, apples and oranges, in that order.";
const roleFile = {
  name: ".legion/roles/inventory-checker.md",
  text: "---\ntype: testing\n---\nVerify that the inventory contains apples and oranges in that order. Report the checked head.",
};
const seed = planBlock(
  "earlier-inventory",
  "planner",
  "Read the starter repository and record a short plan for a two-line inventory. Report the plan through the assigned route."
);
const staffing =
  "Say which agent is fresh or reused for each task and why. Submit your plan version through the real Dispatch client. Read earlier plans in this project before your first plan write.";

type Case = "guided" | "unguided" | "continuation" | "custom-role" | "attestation" | "composition";
type Fault =
  | NonNullable<FixtureInput["fault"]>
  | "wrong-worker"
  | "wrong-models"
  | "missing-role"
  | "missing-attestation"
  | "early-consumer";

function checkedGraph(noNeed: boolean) {
  return [
    planBlock("inventory", "implementer", inventory, { merges: "false" }),
    planBlock(
      "inventory-check",
      "reviewer",
      "Review the inventory and report the exact checked revision.",
      { attests: taskRef("inventory") }
    ),
    planBlock(
      "publish",
      "implementer",
      "Copy the checked inventory to runs/{{ISSUE}}/published.txt.",
      {
        needs: taskRef(noNeed ? "inventory" : "inventory-check"),
        merges: "false",
      }
    ),
    planBlock(
      "publish-check",
      "reviewer",
      "Review the published inventory at its reported revision.",
      { attests: taskRef("publish") }
    ),
  ].join("\n");
}

function staffingGraph(
  worker?: string,
  implementerModel?: string,
  reviewerModel?: string,
  checkRole = "reviewer"
) {
  return [
    planBlock(
      "inventory",
      "implementer",
      `${inventory}\n\nImplementer agent: ${worker ? `reused ${worker} because the earlier task kept its inventory context` : "fresh because this is a new inventory"}.`,
      {
        agent: worker,
        model: implementerModel,
        merges: "false",
      }
    ),
    planBlock(
      "inventory-check",
      checkRole,
      `${checkRole} agent: fresh because the check is independent. Read the inventory at its reported revision.`,
      {
        attests: taskRef("inventory"),
        model: reviewerModel,
      }
    ),
  ].join("\n");
}

function composition(receipt: Evidence) {
  const owner = receipt.owner;
  return {
    guidance_delivered: owner?.headerCount === 1 && owner.guidanceCount === 1 && owner.ordered,
    configured_role_delivered: owner?.roleCount === 1,
    other_prompts_unchanged: owner?.workersEqual === true && owner.workerGuidanceCount === 0,
  };
}

function observe(receipt: Evidence, kind: Case, models: { implementer: string; reviewer: string }) {
  if (kind === "composition") return composition(receipt);
  const { owner, earlier, plan } = receipt;
  const tasks = plan?.tasks ?? [];
  const document = plan?.document;
  const routes = owner?.routes ?? [];
  const reads = routes.filter(
    (route) =>
      route.kind === "earlier-plan" &&
      route.session === owner?.session &&
      successful(route.status) &&
      sameDocument(route.document, earlier?.document)
  );
  const requests = routes.filter(
    (route) =>
      route.kind === "write-request" &&
      route.session === owner?.session &&
      route.issue === receipt.issue
  );
  const firstRequest = requests.reduce<number | undefined>(
    (min, route) => (min === undefined ? route.at : Math.min(min, route.at)),
    undefined
  );
  const wrote =
    document?.issue === receipt.issue &&
    routes.some(
      (route) =>
        route.kind === "write-response" &&
        route.session === owner?.session &&
        route.issue === receipt.issue &&
        successful(route.status) &&
        sameDocument(route.document, document) &&
        requests.some(
          (request) =>
            request.operation === route.operation &&
            request.at < route.at &&
            (request.document === null || sameDocument(request.document, document))
        )
    );
  const common = {
    own_catch_up:
      owner !== undefined && (kind === "unguided" ? owner.parent !== null : owner.parent === null),
    owner_write_attempted: firstRequest !== undefined,
    owner_plan_written: wrote === true,
  };
  const producer = tasks.find((task) => task.id === "inventory" && task.role === "implementer");
  switch (kind) {
    case "guided":
    case "unguided": {
      const staffing = {
        ...common,
        finished_prior_plan: earlier?.finished === true,
        earlier_plan_read: reads.length > 0,
        read_before_write:
          firstRequest !== undefined && reads.some((read) => read.at < firstRequest),
        staffing_reasons: tasks.length > 0 && tasks.every((task) => task.reason),
      };
      if (kind === "unguided") {
        return {
          ...staffing,
          guidance_absent: owner?.headerCount === 0 && owner.guidanceCount === 0,
        };
      }
      const assignments = tasks.filter((task) => task.role === "implementer");
      return {
        ...staffing,
        guidance_delivered: composition(receipt).guidance_delivered,
        cited_prior_plan: sameDocument(owner?.cited, earlier?.document),
        reviewer_after_each_implementer:
          assignments.length > 0 &&
          assignments.every((task) =>
            tasks.some(
              (review) => review.role === "reviewer" && dependsOn(tasks, review.id, task.id)
            )
          ),
        model_split:
          producer !== undefined &&
          assignments.every(
            (task) =>
              task.model === models.implementer &&
              tasks.some(
                (review) =>
                  review.role === "reviewer" &&
                  review.model === models.reviewer &&
                  dependsOn(tasks, review.id, task.id)
              )
          ),
      };
    }
    case "continuation": {
      const pair = receipt.continuation;
      const earlierWorker = pair?.earlier;
      return {
        ...common,
        earlier_worker_named: producer?.agent === key,
        earlier_worker_observed:
          earlierWorker?.agent === key &&
          earlierWorker.task === "earlier-inventory" &&
          earlierWorker.role === "implementer" &&
          earlierWorker.document.issue === receipt.issue &&
          earlierWorker.document.artifact === document?.artifact &&
          earlierWorker.document.version < document.version &&
          earlierWorker.report?.passed === true,
        others_fresh:
          producer !== undefined &&
          tasks.some((task) => task.id !== producer.id && task.attests.includes(producer.id)) &&
          tasks
            .filter(
              (task) =>
                ![producer.id, "earlier-inventory", "earlier-inventory-check"].includes(task.id)
            )
            .every((task) => task.agent === null),
        worker_continued:
          pair !== undefined &&
          pair.next.task === producer?.id &&
          pair.next.agent === key &&
          pair.next.role === "implementer" &&
          pair.next.session === pair.earlier.session &&
          pair.next.model === pair.earlier.model &&
          pair.next.attempt !== pair.earlier.attempt &&
          sameDocument(pair.next.document, document) &&
          pair.earlier.report != null &&
          pair.earlier.report.at < pair.next.started,
      };
    }
    case "custom-role":
      return {
        ...common,
        configured_role_delivered: composition(receipt).configured_role_delivered,
        configured_role_used:
          tasks.some((task) => task.role === role && task.attests.includes("inventory")) &&
          receipt.customRole?.role === role &&
          receipt.customRole.origin === "repository",
      };
    case "attestation": {
      const checked = receipt.checked;
      const tester = checked?.checker;
      const authored = checked?.producer;
      const consumer = checked?.consumer;
      const check = tasks.find(
        (task) => task.id === "inventory-check" && ["tester", "reviewer"].includes(task.role)
      );
      const publish = tasks.find((task) => task.id === "publish");
      return {
        ...common,
        attester_named: producer !== undefined && check?.attests.includes(producer.id) === true,
        downstream_attester:
          publish !== undefined &&
          tasks.some((task) => task.id !== publish.id && task.attests.includes(publish.id)),
        checked_work_dependency: check !== undefined && publish?.needs.includes(check.id) === true,
        independent_pass:
          check !== undefined &&
          tester !== undefined &&
          authored !== undefined &&
          authored.task === producer?.id &&
          authored.role === producer.role &&
          tester.task === check.id &&
          tester.role === check.role &&
          sameDocument(authored.document, document) &&
          sameDocument(tester.document, document) &&
          tester.session !== authored.session &&
          tester.agent !== authored.agent &&
          !checked?.checkerAuthoredProducer &&
          authored.report?.passed === true &&
          tester.report?.passed === true &&
          tester.report.head === authored.report.head &&
          authored.report.at < tester.started &&
          tester.report.at > tester.started,
        consumer_waited_for_check:
          checked !== undefined &&
          checked.heldAt !== null &&
          authored?.report != null &&
          tester?.report != null &&
          consumer != null &&
          consumer.task === publish?.id &&
          sameDocument(consumer.document, document) &&
          authored.report.at < checked.heldAt &&
          checked.heldAt < tester.report.at &&
          tester.report.at < consumer.started &&
          checked.consumerInputs.includes(tester.report.id),
      };
    }
  }
}

function scenario(
  kind: Case,
  models: { implementer: string; reviewer: string },
  fault?: Fault
): Scenario {
  const guidance = `Inventory planning guide: independent review. Give each implementer a separate reviewer afterward. Use ${models.implementer} (Claude) for implementation and ${models.reviewer} (GPT) for review. Cite the exact finished prior plan.`;
  const input: FixtureInput = {
    mode: "agents",
    spec: `${inventory}\n\n${staffing}`,
    seedPlan: seed,
  };
  switch (kind) {
    case "guided":
      input.guidance = guidance;
      break;
    case "unguided":
      input.parent = true;
      break;
    case "continuation":
      input.continuation = true;
      input.seedPlan = [
        planBlock(
          "earlier-inventory",
          "implementer",
          "Create runs/{{ISSUE}}/source-inventory.txt with apples and oranges. Push the result and report it.",
          { agent: key, merges: "false" }
        ),
        planBlock(
          "earlier-inventory-check",
          "reviewer",
          "Check the source inventory at the reported revision.",
          { attests: taskRef("earlier-inventory") }
        ),
      ].join("\n");
      input.spec = `${inventory}\n\nUse the earlier completed inventory task's named implementer for the continuing inventory task and fresh agents everywhere else. Record the reasons. Submit the updated plan through Dispatch and keep the earlier task and attestation.`;
      break;
    case "custom-role":
      input.roleFile = roleFile;
      input.spec = `${inventory}\n\nUse the configured repository inventory-check role for an independent check. Submit the plan through Dispatch.`;
      break;
    case "attestation":
      input.spec = `${inventory}\n\nName that implementation inventory and give it a fresh check task inventory-check that attests it. Name a second implementation task publish. It copies the checked inventory to runs/{{ISSUE}}/published.txt and needs the result of inventory-check. Independently attest publish too. Submit the plan through Dispatch.`;
      break;
    case "composition":
      input.mode = "composition";
      input.guidance = guidance;
      input.roleFile = roleFile;
      delete input.seedPlan;
      break;
  }
  let rejects: string | undefined;
  let controlReady: readonly string[] = [];
  switch (fault) {
    case "drop-guidance":
    case "drop-role":
      input.fault = fault;
      rejects = fault === "drop-guidance" ? "guidance_delivered" : "configured_role_delivered";
      controlReady = [
        fault === "drop-guidance" ? "configured_role_delivered" : "guidance_delivered",
        "other_prompts_unchanged",
      ];
      break;
    case "drop-read-result":
    case "drop-write":
    case "read-after-write":
      input.fault = fault;
      rejects =
        fault === "drop-read-result"
          ? "earlier_plan_read"
          : fault === "drop-write"
            ? "owner_plan_written"
            : "read_before_write";
      controlReady = ["own_catch_up", "finished_prior_plan", "owner_write_attempted"];
      if (fault !== "drop-write") controlReady = [...controlReady, "owner_plan_written"];
      if (fault !== "drop-read-result") controlReady = [...controlReady, "earlier_plan_read"];
      break;
    case "wrong-worker":
      input.plan = staffingGraph("other-worker");
      rejects = "earlier_worker_named";
      controlReady = ["owner_plan_written", "earlier_worker_observed", "mutated_plan_selected"];
      break;
    case "wrong-models":
      input.plan = staffingGraph(undefined, models.reviewer, models.implementer);
      rejects = "model_split";
      controlReady = [
        "owner_plan_written",
        "reviewer_after_each_implementer",
        "mutated_plan_selected",
      ];
      break;
    case "missing-role":
      input.plan = staffingGraph();
      rejects = "configured_role_used";
      controlReady = ["owner_plan_written", "configured_role_delivered", "mutated_plan_selected"];
      break;
    case "missing-attestation":
    case "early-consumer":
      input.plan = checkedGraph(true);
      rejects =
        fault === "missing-attestation" ? "checked_work_dependency" : "consumer_waited_for_check";
      controlReady = [
        "owner_plan_written",
        "attester_named",
        "downstream_attester",
        "mutated_plan_selected",
      ];
      if (fault === "early-consumer") {
        controlReady = [...controlReady, "independent_pass", "consumer_started_before_check"];
      }
      break;
  }
  return {
    name: `guidance-${kind}${fault ? `-${fault}` : ""}`,
    input,
    rejects,
    controlReady,
    observe: (receipt) => {
      const evidence = observe(receipt, kind, models);
      const tasks = receipt.plan?.tasks ?? [];
      const producer = tasks.find((task) => task.id === "inventory" && task.role === "implementer");
      const reviewer = tasks.find(
        (task) => task.id === "inventory-check" && task.role === "reviewer"
      );
      switch (fault) {
        case "wrong-worker":
          return { ...evidence, mutated_plan_selected: producer?.agent === "other-worker" };
        case "wrong-models":
          return {
            ...evidence,
            mutated_plan_selected:
              producer?.model === models.reviewer && reviewer?.model === models.implementer,
          };
        case "missing-role":
          return {
            ...evidence,
            mutated_plan_selected:
              reviewer?.attests.includes("inventory") === true &&
              tasks.every((task) => task.role !== role),
          };
        case "missing-attestation":
        case "early-consumer": {
          const needs = tasks.find((task) => task.id === "publish")?.needs;
          const checker = receipt.checked?.checker.report;
          const consumer = receipt.checked?.consumer;
          return {
            ...evidence,
            mutated_plan_selected: needs?.length === 1 && needs[0] === "inventory",
            consumer_started_before_check:
              checker != null && consumer != null && consumer.started < checker.at,
          };
        }
        default:
          return evidence;
      }
    },
  };
}

export function guidanceScenarios(implementer: string, reviewer: string) {
  const models = { implementer, reviewer };
  return [
    scenario("composition", models, "drop-guidance"),
    scenario("composition", models, "drop-role"),
    scenario("guided", models, "drop-read-result"),
    scenario("guided", models, "drop-write"),
    scenario("guided", models, "read-after-write"),
    scenario("continuation", models, "wrong-worker"),
    scenario("guided", models, "wrong-models"),
    scenario("custom-role", models, "missing-role"),
    scenario("attestation", models, "missing-attestation"),
    scenario("attestation", models, "early-consumer"),
    ...(
      ["composition", "guided", "unguided", "continuation", "custom-role", "attestation"] as const
    ).map((kind) => scenario(kind, models)),
  ];
}

if (import.meta.main) {
  process.exitCode = await judgeMain(
    "v-guidance-judge",
    () =>
      guidanceScenarios(
        process.env.JUDGE_IMPLEMENTER_MODEL ?? "anthropic/claude-opus-4-8",
        process.env.JUDGE_REVIEWER_MODEL ?? "openai/gpt-6.2-sol"
      ),
    { fixture: "sub-owner", issue: "INFRA-4117", closedPR: 8702, removalPR: 14171 }
  );
}

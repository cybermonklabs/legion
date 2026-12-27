import type { LegionGrant } from "@legion/contracts/legion-api";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import type {
  DaemonRestartRetry,
  LegionDaemonClient,
  StateReader,
} from "@legion/pi-shared/daemon-client";
import {
  type ClaimCapability,
  legionToolDescription,
  PHASE_OP_SENTENCES,
  type PhaseOpRuntime,
  pluginBuildOf,
} from "@legion/pi-shared/legion-phase-ops";
import {
  ARCHITECT_OPERATIONS,
  CONTROLLER_OPERATIONS,
} from "@legion/pi-shared/legion-role-descriptions";
import {
  executeRoleOp,
  ROLE_OPERATIONS,
  type RoleOpSession,
  roleToolFields,
} from "@legion/pi-shared/legion-role-ops";
import type { PiApi, RegisteredTool, SessionContext } from "@legion/pi-shared/pi-types";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
import pkg from "../package.json";

const BUILD = pluginBuildOf(pkg, import.meta.dir);

export interface LegionClaimToolSession extends ClaimCapability {
  readonly kind: "architect" | "phase-worker";
}

export interface LegionControllerToolSession {
  readonly kind: "controller";
  readonly sessionID: string;
  readonly reader: StateReader;
}

export type LegionToolSession = LegionClaimToolSession | LegionControllerToolSession;

export function createLegionTool(deps: {
  readonly pi: PiApi;
  readonly daemon: () => LegionDaemonClient;
  readonly session: (context: SessionContext) => LegionToolSession;
  readonly controllerGrant: (sessionId: string) => Promise<LegionGrant>;

  readonly onUpdateAnswered: (context: SessionContext) => void;
  readonly onWaitDeclared?: (context: SessionContext, id: string) => void;
  readonly env?: PhaseOpRuntime["env"];
  readonly handoffReport: PhaseOpRuntime["handoffReport"];
  readonly branchHead: PhaseOpRuntime["branchHead"];
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly restartClock?: Pick<DaemonRestartRetry, "now" | "sleep">;
}): RegisteredTool {
  const {
    pi,
    daemon,
    session,
    controllerGrant,
    onUpdateAnswered,
    handoffReport,
    branchHead,
    dispatch,
    restartClock,
  } = deps;
  return {
    name: "legion",
    label: "legion",
    description: legionToolDescription({
      envoyPublish: "envoy_publish",
      before:
        "Every role can call `read_build`. Controllers use the Controller operations section. " +
        "Architects and phase workers use the shared operations for their assigned roles. " +
        "Architects use the Architect operations section.\n\n" +
        PHASE_OP_SENTENCES.readRecord,
      after:
        PHASE_OP_SENTENCES.requestBackwardMove +
        PHASE_OP_SENTENCES.reportDefect +
        PHASE_OP_SENTENCES.submitReview +
        PHASE_OP_SENTENCES.readBuild +
        `\n\n${ARCHITECT_OPERATIONS}\n${CONTROLLER_OPERATIONS}`,
    }),
    defaultInactive: true,
    parameters: pi.zod.object({
      op: pi.zod.enum([...new Set([...ROLE_OPERATIONS.architect, ...ROLE_OPERATIONS.controller])]),
      ...roleToolFields(pi.zod, ["architect", "controller"]),
    }),
    execute: async (_id, parameters, signal, onUpdate, context) => {
      const restart: DaemonRestartRetry = {
        ...restartClock,
        ...(signal === undefined ? {} : { signal }),
        onRetrying: (message) => {
          if (typeof onUpdate === "function") {
            onUpdate({ content: [{ type: "text", text: message }], details: {} });
          }
        },
      };
      try {
        const active = session(context);
        const acting: RoleOpSession =
          active.kind === "controller"
            ? {
                kind: active.kind,
                reader: active.reader,
                grant: () => controllerGrant(active.sessionID),
              }
            : { kind: active.kind, claim: active };
        const answer = await executeRoleOp(
          {
            daemon: daemon(),
            session: acting,
            build: BUILD,
            handoffReport,
            branchHead,
            dispatch,
            restart,
            onWaitDeclared: (id) => deps.onWaitDeclared?.(context, id),
            ...(deps.env === undefined ? {} : { env: deps.env }),
          },
          parameters
        );
        if (parameters.op === "ready_for_update") onUpdateAnswered(context);
        return typeof answer === "string"
          ? toolSuccess(answer)
          : toolSuccess(JSON.stringify(answer), answer);
      } catch (error) {
        return toolFailure(error);
      }
    },
  };
}

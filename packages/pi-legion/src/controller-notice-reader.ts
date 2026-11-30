import type { LegionGrant } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import { LegionDaemonApiError, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type {
  ControllerNoticeRead,
  ControllerNoticeReading,
} from "@legion/pi-shared/role-claim-bridge";

/**
 * Read back daemon notices for one controller registration. The controller session sets
 * `readControllerNotice` once the daemon holds its registration and before it claims the
 * controller role, in either launch form. A daemon notice reaches the controller over Envoy as a
 * hint naming its outbox key, and the notice pi-envoy shows is the one this read answers.
 *
 * Each read asks the daemon with a controller grant `grant` mints from the registration's secret
 * (`POST /legion/v1/controller/notice`), so only the project's registered controller reads a
 * notice back, and only a notice of its own project's controller: the daemon answers
 * `NOTICE_NOT_FOUND` for any other key (`none`).
 *
 * Whether the daemon serves the read-back follows the daemon API contract's own rule: the daemon
 * states its contract on every answer (`Legion-Daemon-Contract`), a contract numbers each change
 * in the order `main` merged it, so a daemon at this build's contract or above serves every route
 * this build calls, and one below it, or one that states none, may not. Such a daemon serves no
 * read-back and marks none of its notices (`unsupported`), and so does one that answers the route
 * 404 with no code, the answer a daemon gives a route it has no handler for. The contract is read
 * once per reader, from `GET /healthz`, and read again after a read of it that failed.
 */
export function controllerNoticeReader(deps: {
  readonly daemon: LegionDaemonClient;
  readonly grant: () => Promise<LegionGrant>;
  readonly pluginContract: number;
}): ControllerNoticeRead {
  let served: boolean | undefined;
  const serves = async (): Promise<boolean> => {
    if (served === undefined) {
      const stated = await deps.daemon.daemonContract();
      served = stated !== undefined && stated >= deps.pluginContract;
    }
    return served;
  };
  return async (key): Promise<ControllerNoticeReading> => {
    try {
      if (!(await serves())) return { kind: "unsupported" };
      if (key === undefined) return { kind: "none" };
      const grant = await deps.grant();
      const answer = await deps.daemon.controllerNotice({ grantId: grant.grantId, key });
      return { kind: "notice", notice: answer.notice, issue: answer.issue };
    } catch (error) {
      if (error instanceof LegionDaemonApiError && error.status === 404) {
        if (error.code === "NOTICE_NOT_FOUND") return { kind: "none" };
        if (error.code === undefined && error.refusalShape) return { kind: "unsupported" };
      }
      return { kind: "failed", why: messageFor(error) };
    }
  };
}

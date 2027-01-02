import { until } from "@legion/test-fixtures/wait";

export const STAND_IN_TOKEN = "/v1/stand-in/token";
export const STAND_IN_SESSION = "/v1/stand-in/session";
export const STAND_IN_TOPICS = "/v1/stand-in/topics";
export const STAND_IN_ROLES = "/v1/stand-in/roles";
export const STAND_IN_ANSWERS = "/v1/stand-in/answers";
export const STAND_IN_END = "/v1/stand-in/end";

export const standInMailSubject = (sessionID: string): string => `stand-in.mail.${sessionID}`;

export const standInRoleSubject = (sessionID: string): string => `stand-in.role.${sessionID}`;

export interface StandInMail {
  readonly id: string;
  readonly raw: string;
  readonly seq?: number;
  readonly storedAt?: string;
  readonly givenAgain?: boolean;
}

export interface MailConnection {
  request(
    subject: string,
    payload: string,
    options: { readonly timeout: number }
  ): Promise<{ readonly data: Uint8Array }>;
}

async function requestUntilTaken(
  connection: MailConnection,
  subject: string,
  payload: string,
  what: string,
  stopped: { readonly error?: unknown }
): Promise<void> {
  let lastError: unknown;
  try {
    await until(what, async () => {
      if (stopped.error !== undefined) throw stopped.error;
      try {
        await connection.request(subject, payload, { timeout: 1_000 });
        return true;
      } catch (error) {
        lastError = error;
        return undefined;
      }
    });
  } catch (error) {
    if (stopped.error !== undefined) throw stopped.error;
    throw new Error(`nothing took the request for ${what}: ${String(lastError)}`, { cause: error });
  }
}

export const sendMail = (
  connection: MailConnection,
  sessionID: string,
  mail: StandInMail,
  stopped: { readonly error?: unknown } = {}
): Promise<void> =>
  requestUntilTaken(
    connection,
    standInMailSubject(sessionID),
    JSON.stringify(mail),
    `${sessionID} to be given the message ${mail.id}`,
    stopped
  );

export const takeRoleFrom = (
  connection: MailConnection,
  sessionID: string,
  role: string,
  holder: string
): Promise<void> =>
  requestUntilTaken(
    connection,
    standInRoleSubject(sessionID),
    JSON.stringify({ role, holder }),
    `${sessionID} to lose the role ${role}`,
    {}
  );

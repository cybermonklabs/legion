import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import { isRole } from "./envoy-native-subjects";

export const ROLE_PUSH_PROTOCOL = 1;

/**
 * Tells the holder of a role that the role's mailbox holds mail. The holder reads the mailbox and
 * ignores a push for an epoch that it does not hold. A push is the body of a message with no
 * header on the session's live subject. A message there with `Envoy-Mailbox-Id` is a live copy of
 * the session's mail (`decodeSessionLiveCopy`), and any other with `Nats-Stream` a frame
 * (`decodeFrame`). NATS puts `Nats-Stream` on both, so `Envoy-Mailbox-Id` comes first. Neither goes
 * to `decodeRolePush`, also where its own reader refuses it: that one sees the body alone and can
 * read a session's mail as a push.
 */
export interface RolePush {
  readonly role: string;
  readonly holder_epoch: number;
}

/** Reads a push and passes over each field that it does not name. */
export function decodeRolePush(body: string | Uint8Array): RolePush {
  const reader = RecordReader.parse("role push", body);
  reader.protocol(ROLE_PUSH_PROTOCOL);
  return {
    role: reader.matching("role", isRole, "a role"),
    holder_epoch: reader.integer("holder_epoch", JSON_SEQUENCE_MAX, 1),
  };
}

export function encodeRolePush(push: RolePush): string {
  const text = encodeRecord({
    protocol: ROLE_PUSH_PROTOCOL,
    role: push.role,
    holder_epoch: push.holder_epoch,
  });
  decodeRolePush(text);
  return text;
}

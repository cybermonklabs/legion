/**
 * Block ids come from `crypto.getRandomValues` because `crypto.randomUUID` is only available in a
 * secure context. A document opened over plain HTTP by a LAN address or host name must still be
 * able to mint a block id (LEGION-461).
 */
export { uuidV4 } from "@legion/contracts/ids";

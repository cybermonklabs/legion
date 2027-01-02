import { z } from "zod";
import { StoredText } from "./plan-tasks";
import { absolutePath, nonEmpty } from "./record-values";
import { approvalPath, DispatchCodeRefusal, httpStatus, instant } from "./scored-runs-contracts";

export const ROUND_TRIP_PATHS = [
  "/api/v1/markdown/round-trip",
  "/api/v1/markdown/file-round-trip",
  "/api/v2/markdown-round-trips",
  "/api/v2/markdown-file-round-trips",
] as const;
export const DispatchReadLine = z
  .strictObject({
    at: instant,
    method: z.enum(["GET", "HEAD", "POST"]),
    path: absolutePath,
    status: httpStatus,
    captured: z.boolean(),
    from: z.enum(["writes", "parser", "session"]).optional(),
    withheld: z.literal(true).optional(),
    approvalPaths: z.array(approvalPath).min(1).optional(),
  })
  .refine(
    (line) =>
      line.method !== "POST" ||
      (ROUND_TRIP_PATHS as readonly string[]).includes(line.path.split("?")[0] ?? ""),
    {
      path: ["path"],
      message: "a POST the stand-in keeps as a read is one of Dispatch's round trips",
    }
  );
export type DispatchReadLine = z.infer<typeof DispatchReadLine>;
export const StandInFault = z.strictObject({
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  fault: nonEmpty,
});
export type StandInFault = z.infer<typeof StandInFault>;
export const DispatchReadsLine = z.union([DispatchReadLine, StandInFault]);
const writeLine = {
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  body: z.string(),
};
export const AnsweredReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(true),
  status: httpStatus,
  brokenPointers: z.array(nonEmpty).min(1).optional(),
  uncheckedCheckBlocks: z.array(nonEmpty).min(1).optional(),
  storedText: StoredText.optional(),
  dispatchRefusal: DispatchCodeRefusal.optional(),
  untypedBody: nonEmpty.optional(),
  approvalPaths: z.array(approvalPath).min(1).optional(),
});
export const RefusedReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(false),
  status: z.literal(403),
  reason: nonEmpty,
});
export const UncapturedReplayWrite = z.strictObject({
  ...writeLine,
  captured: z.literal(false),
  status: z.literal(404),
  reason: nonEmpty,
});
export const ReplayWriteLine = z.union([
  z.strictObject(writeLine),
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type ReplayWriteLine = z.infer<typeof ReplayWriteLine>;
export const AnsweredWriteLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type AnsweredWriteLine = z.infer<typeof AnsweredWriteLine>;
export type AnsweredReplayWrite = z.infer<typeof AnsweredReplayWrite>;
export type RefusedReplayWrite = z.infer<typeof RefusedReplayWrite>;
export type UncapturedReplayWrite = z.infer<typeof UncapturedReplayWrite>;
export function isAnsweredWrite(write: ReplayWriteLine): write is AnsweredReplayWrite {
  return "answered" in write && write.answered;
}
export const DispatchWritesLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
  StandInFault,
]);

export const ReadPath = z
  .string()
  .regex(/^\/api\/v[12]\/[!-~]+$/)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return (
      `${url.pathname}${url.search}` === value && url.hash === "" && !url.searchParams.has("as_of")
    );
  });
const capturedAnswer = {
  path: ReadPath,
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
};
export const CapturedRead = z.union([
  z.strictObject({ ...capturedAnswer, body: z.string() }),
  z.strictObject({ ...capturedAnswer, bodyBase64: z.base64() }),
]);
export type CapturedRead = z.infer<typeof CapturedRead>;
export const DocumentText = z.looseObject({ markdown: z.string() });

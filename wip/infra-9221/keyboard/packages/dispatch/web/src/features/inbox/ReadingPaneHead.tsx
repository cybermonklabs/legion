import { createContext, type ReactNode, useContext } from "react";
import { Link } from "react-router-dom";

import type {
  ApprovalGateLine,
  Artifact,
  AskBlockArtifact,
  InboxRow,
  MyReplyRow,
} from "../../api/types";
import { PriorityControl } from "../../components/list/priority";
import { approvalPillClassName } from "../../components/Pill";
import { issueProject } from "../../lib/issue-key";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, secondaryButtonCompact } from "../../theme/shell-classes";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { ApprovalChip } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { issuePriority } from "../issue/issue-priority";
import { blockFragment } from "../refs/block-reference";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute, itemRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { ariaKeyshortcuts, useActionKeys } from "../shell/keymap";
import { KeyHints } from "../shell/ShortcutHelp";
import {
  ApprovalRequestReview,
  requestDocumentsApproved,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { AssignToMe, useAskAssign } from "./AssignToMe";
import { askIssueKey } from "./ask-name";
import { DismissControl } from "./DismissControl";
import { rowApprovalGate, threadReferenceRoute } from "./list-row";
import { gateLineState, gateLineWords } from "./RowMarks";
import { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";
import { useControlName } from "./useControlName";

const END_PLACE =
  "ml-auto flex min-h-11 w-full max-w-[28rem] shrink-0 flex-wrap items-start justify-end gap-x-2 gap-y-1";

export const PANE_HEAD_ACTIONS = ["skip-to-answer", "next-change", "open-at-section"] as const;

function HeadKeyHint({ keys }: { keys: readonly string[] }): ReactNode {
  return keys.length === 0 ? null : (
    <span aria-hidden="true" className="inline-flex">
      <KeyHints keys={keys} />
    </span>
  );
}

function ApprovalLines({
  gate,
  review,
  reviewDocument,
}: {
  gate: readonly ApprovalGateLine[] | undefined;
  review?: ReactNode;
  reviewDocument?: string | undefined;
}): ReactNode {
  if (gate === undefined || gate.length === 0) return null;
  return (
    <ul
      aria-label="Approvals"
      className="flex w-full min-w-0 flex-col gap-1"
      data-inbox-approval-lines=""
    >
      {gate.map((line) => {
        const step = gateStepLabel(line.step);
        const state = line.approval?.state ?? "draft";
        return (
          <li
            className="flex min-w-0 flex-wrap items-center gap-2"
            data-inbox-approval-line={line.step ?? ""}
            key={line.step ?? "primary"}
          >
            {step === undefined ? null : (
              <span className={`text-xs font-medium ${textMutedOnCanvas}`}>{step}</span>
            )}
            {reviewDocument === line.artifact_id ? (
              review
            ) : (
              <span
                className={approvalPillClassName(state)}
                data-inbox-approval-state={gateLineState(state)}
              >
                {gateLineWords(line.approval)}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

type IssueDocument = Pick<AskBlockArtifact, "primary" | "slug">;

export interface QuestionDocument {
  blockId: string;
  document: IssueDocument;
  issueKey: string;
}

function issueDocumentPath(issueKey: string, document: IssueDocument): string {
  return buildReferencePath(
    documentRoute({
      issue_key: issueKey,
      kind: "doc",
      primary: document.primary,
      project: issueProject(issueKey),
      session_id: null,
      slug: document.slug,
    })
  );
}

function atBlock(path: string, blockId: string | null | undefined): string {
  return blockId === undefined || blockId === null ? path : `${path}${blockFragment(blockId)}`;
}

function issueDocumentOf(ask: InboxRow): IssueDocument | undefined {
  if (ask.kind === "approval" && ask.approval !== undefined) {
    return ask.approval_artifact;
  }
  if (ask.block_id !== undefined && ask.block_id !== null) {
    return ask.block_artifact;
  }
  if (ask.anchor !== null) {
    return ask.anchor_artifact;
  }
  return undefined;
}

function openPagePath(ask: InboxRow, sectionBlockId: string | undefined): string | undefined {
  const issueKey = askIssueKey(ask);
  const blockId = sectionBlockId ?? ask.block_id ?? ask.anchor?.block_id;
  if (issueKey !== null) {
    const document = issueDocumentOf(ask);
    return document === undefined
      ? buildIssuePath({ key: issueKey, kind: "issue" })
      : atBlock(issueDocumentPath(issueKey, document), blockId);
  }
  if (ask.document === undefined) {
    return undefined;
  }
  const route = documentRoute({
    issue_key: null,
    kind: "doc",
    primary: false,
    project: ask.document.project,
    session_id: null,
    slug: ask.document.slug,
  });
  return atBlock(buildReferencePath(route), blockId);
}

export interface HeadReviews {
  readonly failed: (askId: string) => void;
  readonly sent: (askId: string) => void;
}

export const HeadReviewsContext = createContext<HeadReviews | undefined>(undefined);

export interface ReadingPaneHeadProps {
  artifact: Artifact | undefined;
  ask: InboxRow;
  onAnswered: (askId: string) => void;
  onNextChange: (() => void) | undefined;
  onSkipToAnswer: (() => void) | undefined;
  sectionBlockId: string | undefined;
  viewer: string | undefined;
}

export function ReadingPaneHead({
  artifact,
  ask,
  onAnswered,
  onNextChange,
  onSkipToAnswer,
  sectionBlockId,
  viewer,
}: ReadingPaneHeadProps): ReactNode {
  const assign = useAskAssign(ask.id);
  const { name, reads } = useControlName(ask, undefined);
  const slots = useContext(ReadingViewSlotsContext);
  const openKeys = useActionKeys("inbox.open-at-section");
  const priorityKeys = useActionKeys("inbox.priority");
  const snoozeKeys = useActionKeys("inbox.snooze");
  const copyKeys = useActionKeys("inbox.copy-ref");
  const skipKeys = useActionKeys("inbox.skip-to-answer");
  const changeKeys = useActionKeys("inbox.next-change");
  const requestChangesKeys = useActionKeys("inbox.request-changes");
  const page = openPagePath(ask, sectionBlockId);
  const reference = itemRoute("ask", ask, ask.document);
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  const requestDocuments = useRequestDocuments(approval, artifact !== undefined);
  const allApproved = requestDocumentsApproved(requestDocuments);
  const reviews = useContext(HeadReviewsContext);
  const lead = approval === undefined ? undefined : artifact;
  const gate = rowApprovalGate({ ask, kind: "ask" });
  const leadChip =
    lead === undefined ? undefined : (
      <ApprovalChip
        approve={false}
        artifact={lead}
        onReviewFailed={() => reviews?.failed(ask.id)}
        onReviewSent={() => reviews?.sent(ask.id)}
        onReviewed={() => onAnswered(ask.id)}
        requestChangesKeys={requestChangesKeys}
        reviewRequest={ask}
        variant="header"
      />
    );
  const reviewDocument =
    lead?.approval !== undefined &&
    lead.approval.state !== "draft" &&
    gate?.some((line) => line.artifact_id === lead.id)
      ? lead.id
      : undefined;

  const title = <InboxOwnerLink ask={ask} elementTiming="inbox-content" rowOwner wrap />;
  const end = approval === undefined ? (
    <ApprovalLines gate={gate} />
  ) : (
    <div className={slots === null ? END_PLACE : "contents"} data-inbox-head-place="">
      {lead === undefined ? null : (
        <ApprovalRequestReview
          artifact={lead}
          ask={ask}
          documents={requestDocuments}
          onAnswered={onAnswered}
        />
      )}
      {reviewDocument === undefined ? leadChip : null}
      <ApprovalLines gate={gate} review={leadChip} reviewDocument={reviewDocument} />
      {lead === undefined || !allApproved ? null : <EarlierApproval approval={approval} />}
    </div>
  );

  return (
    <PaneHead end={end} title={slots === null ? title : undefined}>
      {slots === null ? null : title}
      {page === undefined ? null : (
        <Link
          aria-keyshortcuts={ariaKeyshortcuts(openKeys) || undefined}
          className={`inline-flex items-center gap-1 text-sm ${linkText} ${linkHoverText}`}
          data-inbox-pane-action={PANE_HEAD_ACTIONS[2]}
          to={page}
        >
          Open page
          <HeadKeyHint keys={openKeys} />
        </Link>
      )}
      {ask.issue_key === null ? null : (
        <span className="inline-flex items-center gap-1">
          <PriorityControl issueKey={ask.issue_key} priority={issuePriority(ask)} />
          <HeadKeyHint keys={priorityKeys} />
        </span>
      )}
      {ask.issue_key !== null &&
      viewer !== undefined &&
      (isUnassigned({ ask, kind: "ask" }) || assign.pending || assign.failed) ? (
        <AssignToMe askId={ask.id} issueKey={ask.issue_key} viewer={viewer} />
      ) : null}
      {}
      {reads}
      <span className="inline-flex items-center gap-1">
        <SnoozeControl
          askId={ask.id}
          label={name}
          snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
        />
        <HeadKeyHint keys={snoozeKeys} />
      </span>
      {reference === undefined ? null : (
        <span className="inline-flex items-center gap-1">
          <CopyRefButton route={reference} />
          <HeadKeyHint keys={copyKeys} />
        </span>
      )}
      {onSkipToAnswer === undefined ? null : (
        <button
          aria-keyshortcuts={ariaKeyshortcuts(skipKeys) || undefined}
          className={secondaryButtonCompact}
          data-inbox-pane-action={PANE_HEAD_ACTIONS[0]}
          onClick={() => {
            onSkipToAnswer();
            slots?.closeMenu();
          }}
          type="button"
        >
          Skip to the answer
          <HeadKeyHint keys={skipKeys} />
        </button>
      )}
      {onNextChange === undefined ? null : (
        <button
          aria-keyshortcuts={ariaKeyshortcuts(changeKeys) || undefined}
          className={secondaryButtonCompact}
          data-inbox-pane-action={PANE_HEAD_ACTIONS[1]}
          onClick={() => {
            onNextChange();
            slots?.closeMenu();
          }}
          type="button"
        >
          Next change
          <HeadKeyHint keys={changeKeys} />
        </button>
      )}
    </PaneHead>
  );
}

export function ThreadPaneHead({
  questionDocument,
  sectionBlockId,
  thread,
}: {
  questionDocument?: QuestionDocument | undefined;
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}): ReactNode {
  const reference = threadReferenceRoute(thread);
  const slots = useContext(ReadingViewSlotsContext);
  const dismissKeys = useActionKeys("inbox.dismiss");
  const title = (
    <ThreadOwnerLine
      className={`min-w-0 text-sm font-semibold [overflow-wrap:anywhere] ${textMutedOnCanvas}`}
      elementTiming="inbox-content"
      thread={thread}
      wrap
    />
  );
  const page =
    questionDocument === undefined
      ? atBlock(thread.ref, sectionBlockId)
      : atBlock(
          issueDocumentPath(questionDocument.issueKey, questionDocument.document),
          sectionBlockId ?? questionDocument.blockId
        );
  const end = (
    <div className={slots === null ? END_PLACE : "contents"} data-inbox-head-place="">
      <DismissControl shown thread={thread} />
      <HeadKeyHint keys={dismissKeys} />
      <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
    </div>
  );
  return (
    <PaneHead end={end} key={thread.thread_id} title={slots === null ? title : undefined}>
      {slots === null ? null : title}
      <WorkspaceLink
        className={`text-sm ${linkText} ${linkHoverText}`}
        data-inbox-owner=""
        data-inbox-pane-action={PANE_HEAD_ACTIONS[2]}
        to={page}
      >
        Open page
      </WorkspaceLink>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
    </PaneHead>
  );
}

import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { usersQuery } from "../../api/queries";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageAvatar, pageLabelChip, pagePaneBg } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectHeaderTrigger,
  badgeSelectHeaderWrapper,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTrigger,
  badgeSelectWrapper,
} from "./badge-select";
import { useIssueAssignee } from "./useIssueAssignee";

const UNASSIGNED = "";

export function assigneeControlName(issueKey: string): string {
  return `Assignee of ${issueKey}`;
}

export function AssigneeControl({
  assignee: host,
  disabled = false,
  issueKey,
  variant = "badge",
}: {
  assignee: string | null;
  disabled?: boolean;
  issueKey: string;
  variant?: "badge" | "header";
}): ReactNode {
  const page = usePageWords();
  const [wanted, setWanted] = useState(false);
  const users = useQuery({ ...usersQuery(), enabled: wanted });
  const [open, setOpen] = useState(false);
  const write = useIssueAssignee(issueKey, host);
  const assignee = write.shown;
  const logins = (users.data ?? []).map((user) => user.login);
  const people = assignee === null || logins.includes(assignee) ? logins : [assignee, ...logins];
  const value = assignee ?? UNASSIGNED;
  const tone = assignee === null ? badgeLow : badgePrimary;
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : assignee === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const label = assignee ?? page?.CONTROL_LABELS.unassigned ?? "Unassigned";
  const mark = assignee === null ? page?.pageChrome : page?.authorText;
  return (
    <>
      <span
        className={`${variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled ? "opacity-50" : ""}`}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        <MultiSelect
          chevron={false}
          choiceKeys
          disabled={disabled}
          emptyMessage={users.isPending ? "Loading people…" : "Nobody matches that."}
          error={users.isError ? "Could not load the people list." : null}
          label={assigneeControlName(issueKey)}
          mode="single"
          onOpenChange={setOpen}
          onPick={(picked) => {
            if (picked !== value) write.submit(picked === UNASSIGNED ? null : picked);
          }}
          open={open}
          optionLabel={(login) => (login === UNASSIGNED ? "Unassigned" : login)}
          options={[UNASSIGNED, ...people]}
          searchLabel="Search people"
          triggerClassName={
            variant === "header"
              ? badgeSelectHeaderTrigger
              : page === null
                ? badgeSelectTrigger
                : badgeSelectPageTrigger
          }
          value={value}
        >
          {variant === "header" ? (
            <span
              className={`inline-flex min-w-0 max-w-full items-center gap-1.5 text-sm leading-5 [overflow-wrap:anywhere] ${
                assignee === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              {assignee === null ? null : (
                <span
                  aria-hidden="true"
                  className={`inline-grid size-5 shrink-0 place-items-center rounded-full text-xs leading-5 font-semibold before:content-[attr(data-initial)] ${pageAvatar}`}
                  data-initial={assignee.charAt(0).toUpperCase()}
                />
              )}
              <span className="min-w-0 [overflow-wrap:anywhere]">{label}</span>
            </span>
          ) : (
            <span
              className={`${page === null ? badgeSelectBadge : badgeSelectPageBadge} ${badgeTone}`}
              {...mark}
            >
              {label}
            </span>
          )}
        </MultiSelect>
      </span>
      {write.failed ? (
        <QueryError
          message={write.error ?? `Could not update the assignee of ${issueKey}.`}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
    </>
  );
}

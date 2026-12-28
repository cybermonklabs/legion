import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useState } from "react";

import { usersQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageLabelChip, pagePaneBg } from "../../theme/classes";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { askWaitingOnPerson } from "../inbox/list-row";
import {
  type AskHandOnWrite,
  type AskHandOnWrites,
  AskHandOnWritesContext,
  useAskHandOn,
  useInboxAskHandOn,
} from "../inbox/useAskHandOn";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTrigger,
  badgeSelectWrapper,
} from "../issue/badge-select";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { ASK_HAND_ON_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";

const NOBODY = Object.freeze({ label: ASK_HAND_ON_WORDS.nobody, value: "" });

export function AskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks?: TextMarks;
}): ReactNode {
  const writes = useContext(AskHandOnWritesContext);
  return writes === undefined ? (
    <OwnAskHandOn ask={ask} assignee={assignee} marks={marks} />
  ) : (
    <InboxAskHandOn ask={ask} assignee={assignee} marks={marks} writes={writes} />
  );
}

function OwnAskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
}): ReactNode {
  return <HandOnControl ask={ask} assignee={assignee} marks={marks} write={useAskHandOn(ask)} />;
}

function InboxAskHandOn({
  ask,
  assignee,
  marks,
  writes,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  writes: AskHandOnWrites;
}): ReactNode {
  return (
    <HandOnControl
      ask={ask}
      assignee={assignee}
      marks={marks}
      write={useInboxAskHandOn(writes, ask)}
    />
  );
}

function HandOnControl({
  ask,
  assignee,
  marks,
  write,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  write: AskHandOnWrite;
}): ReactNode {
  const [wanted, setWanted] = useState(false);
  const people = useQuery({
    ...usersQuery(),
    enabled: wanted,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const [open, setOpen] = useState(false);
  const page = usePageWords();
  const held = useHeldThroughAnswer(write.pending);
  const waitingOn = askWaitingOnPerson(ask) ?? "";
  const logins = (open ? (people.data ?? []) : [])
    .map((user) => user.login)
    .filter((login) => login !== assignee);
  const others =
    waitingOn === "" || waitingOn === assignee || logins.includes(waitingOn)
      ? logins
      : [waitingOn, ...logins];
  const options = assignee === null ? others : [assignee, ...others];
  const handedOnBy = ask.asked_of_by ?? "";
  const handedOnAt = ask.asked_of_at ?? null;
  const tone = waitingOn === "" ? badgeLow : badgePrimary;
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : waitingOn === ""
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const askedOf =
    marks === undefined ? (
      `${ASK_HAND_ON_WORDS.asked_of} ${waitingOn}`
    ) : (
      <span>
        {`${ASK_HAND_ON_WORDS.asked_of} `}
        {authored(marks, waitingOn)}
      </span>
    );
  return (
    <div
      className={`mt-1.5 flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs ${page === null ? textMutedOnSurface : pageQuietText}`}
    >
      {}
      <span
        className={page === null ? badgeSelectWrapper : badgeSelectPageWrapper}
        data-ask-hand-on={ask.id}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        <MultiSelect
          ariaDisabled={held}
          chevron={false}
          choiceKeys
          disabledOption={NOBODY}
          emptyMessage={people.isPending ? "Loading people…" : "Nobody matches that."}
          error={people.isError ? "Could not load the people list." : null}
          label={ASK_HAND_ON_WORDS.hand_to}
          mode="single"
          onOpenChange={(next) => setOpen(next && !held)}
          onPick={(login) => {
            if (held) return;
            if (login !== waitingOn) write.submit(login);
          }}
          open={open}
          optionLabel={(login) =>
            login === assignee ? `${login} ${ASK_HAND_ON_WORDS.assignee}` : login
          }
          options={options}
          searchLabel="Search people"
          triggerClassName={page === null ? badgeSelectTrigger : badgeSelectPageTrigger}
          value={waitingOn}
        >
          <span
            className={`${page === null ? badgeSelectBadge : badgeSelectPageBadge} ${badgeTone}`}
            {...marks?.pageChrome}
          >
            {write.pending
              ? ASK_HAND_ON_WORDS.handing_on
              : waitingOn === ""
                ? ASK_HAND_ON_WORDS.asked_of_nobody
                : askedOf}
          </span>
        </MultiSelect>
      </span>
      {handedOnBy === "" || handedOnAt === null ? null : (
        <span
          className={page === null ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}
          {...marks?.pageChrome}
        >
          {`${ASK_HAND_ON_WORDS.handed_on_by} `}
          {authored(marks, handedOnBy)} <Timestamp at={handedOnAt} />
        </span>
      )}
      <HandOnOutcome className="basis-full" marks={marks} write={write} />
    </div>
  );
}

export function HandOnOutcome({
  className,
  marks,
  write,
}: {
  className: string;
  marks?: TextMarks;
  write: AskHandOnWrite;
}): ReactNode {
  return (
    <>
      {write.failed ? (
        <div className={className} {...marks?.authorText}>
          <QueryError
            message={write.error ?? ASK_HAND_ON_WORDS.failed}
            onRetry={write.retry}
            retrying={write.pending}
          />
        </div>
      ) : null}
      {write.kept === undefined ? null : <KeptNoteNotice className={className} kept={write.kept} />}
    </>
  );
}

import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import {
  anyPendingMutation,
  type PendingMutationFilters,
  useAnyPendingMutation,
} from "../api/pending-writes";

const PAST_DEADLINE = "past-deadline";

export function pastDeadlineKey(mutationKey: MutationKey): MutationKey {
  return [...mutationKey, PAST_DEADLINE];
}

export interface Sending {
  readonly sending: boolean;
  readonly sendingNow: () => boolean;
}

export function useSending(
  mutationKey: MutationKey,
  { untilDeadline = false }: { readonly untilDeadline?: boolean } = {}
): Sending {
  const queryClient = useQueryClient();
  const filters = useMemo<PendingMutationFilters>(
    () =>
      untilDeadline
        ? {
            mutationKey,
            predicate: (mutation) => mutation.options.mutationKey?.at(-1) !== PAST_DEADLINE,
          }
        : { mutationKey },
    [mutationKey, untilDeadline]
  );
  const sending = useAnyPendingMutation(filters);
  const sendingNow = useCallback(
    () => anyPendingMutation(queryClient, filters),
    [filters, queryClient]
  );
  return { sending, sendingNow };
}

import { useEffect, useState } from "react";

import { waitWords } from "./run-states";

export function useWaitWords(until: string | undefined): string | undefined {
  const [reached, setReached] = useState<string>();
  const waited =
    until !== undefined && until !== reached && Date.now() < Date.parse(until) ? until : undefined;
  useEffect(() => {
    if (waited === undefined) return;
    const timer = window.setTimeout(() => setReached(waited), Date.parse(waited) - Date.now());
    return () => window.clearTimeout(timer);
  }, [waited]);
  return waited === undefined ? undefined : waitWords(waited);
}

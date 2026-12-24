import { Plugin, type Transaction } from "@milkdown/kit/prose/state";
import { AddMarkStep, RemoveMarkStep, type Step } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";

import { isRecordMarkRemoval, RECORD_MARK_TYPES } from "./record-mark-retype";

const stamped = new WeakSet<Transaction>();

function isRecordMarkStep(step: Step): step is AddMarkStep | RemoveMarkStep {
  return (
    (step instanceof AddMarkStep || step instanceof RemoveMarkStep) &&
    RECORD_MARK_TYPES.has(step.mark.type.name)
  );
}

interface Span {
  from: number;
  to: number;
}

function merged(spans: readonly Span[]): Span[] {
  const sorted = [...spans].sort((a, b) => a.from - b.from);
  const result: Span[] = [];
  for (const span of sorted) {
    const last = result[result.length - 1];
    if (last !== undefined && span.from <= last.to) last.to = Math.max(last.to, span.to);
    else result.push({ ...span });
  }
  return result;
}

function takesNothing(steps: readonly (AddMarkStep | RemoveMarkStep)[]): boolean {
  const removed = new Map<string, Span[]>();
  const added = new Map<string, Span[]>();
  for (const step of steps) {
    const spans = step instanceof RemoveMarkStep ? removed : added;
    const key = `${step.mark.type.name} ${step.mark.attrs.id}`;
    spans.set(key, [...(spans.get(key) ?? []), { from: step.from, to: step.to }]);
  }
  for (const [key, spans] of removed) {
    const back = merged(added.get(key) ?? []);
    const lost = merged(spans).some(
      (span) => !back.some((kept) => kept.from <= span.from && span.to <= kept.to)
    );
    if (lost) return false;
  }
  return true;
}

export const recordMarkHistoryPlugin = $prose(
  () =>
    new Plugin({
      appendTransaction(transactions, _oldState, newState) {
        const last = transactions[transactions.length - 1];
        if (last === undefined) return null;
        const root: Transaction = last.getMeta("appendedTransaction") ?? last;
        if (last === root || !stamped.has(root) || last.getMeta("addToHistory") === false) {
          return null;
        }
        return newState.tr.setMeta("addToHistory", false);
      },
      filterTransaction(transaction) {
        if (transaction.steps.length === 0 || transaction.getMeta("addToHistory") === false) {
          return true;
        }
        const steps = transaction.steps;
        if (!steps.every(isRecordMarkStep)) return true;
        if (isRecordMarkRemoval(transaction) || takesNothing(steps)) {
          transaction.setMeta("addToHistory", false);
          stamped.add(transaction);
        }
        return true;
      },
    })
);

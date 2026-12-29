interface PlanContext {
  readonly openPlanReview: () => Promise<boolean>;
  readonly resolvePlanReview: (reviewId: string, choice: "execute") => boolean;
}

interface PlanHost {
  on(event: "agent_end", handler: (event: unknown, context: PlanContext) => void): void;
  on(
    event: "plan_review_requested",
    handler: (event: { readonly reviewId: string }, context: PlanContext) => void
  ): void;
}

export default function approvePlans(pi: PlanHost): void {
  pi.on("agent_end", (_event, context) => {
    setTimeout(() => void context.openPlanReview(), 0);
  });
  pi.on("plan_review_requested", ({ reviewId }, context) => {
    setTimeout(() => void context.resolvePlanReview(reviewId, "execute"), 0);
  });
}

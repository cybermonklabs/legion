# Diagnose the third round

1. **Find the root cause.** Weigh what every round found.
   State the architectural problem the findings come from.
   Suggest how the new plan from the planner, tester and reviewer fixes that problem instead of patching each finding separately.

2. **Suggest a split if a part cannot settle in this pull request.** Suggest moving that part to another pull request of the same team.
   It stays a requirement unless the person approves a spec version that says otherwise.

3. **Call out spec changes separately.** A finding that changes what the spec requires or what a check proves is a spec change for the person.
   It does not replace the new plan.

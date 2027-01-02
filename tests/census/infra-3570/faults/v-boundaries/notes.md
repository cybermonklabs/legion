# v-boundaries (and v-boundaries-combined, same text and rows)
- Fault 2 (deny a valid acquisition) stands for the main sentence: the authorized take of original child work by another project's team. Mutant 2.patch; failure: no racing take holds the task (both takes 403).
- Fault 3 (detach through a bulk write): unlink_children is checked twice, when the status-change plan is judged and when each child's write is decided. The mutant skips both checks for unlink_children steps only. It is one fault in two spots of one patch. The clear_on_PATCH cases stay green with it in, so only the bulk route detaches.
- Fault 6 (other project's controller exercises the source controller's rights): the control_case row is kept. The case runs and passes at the base commit (logs/base-issuestate.log).

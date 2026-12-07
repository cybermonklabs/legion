# Tests named before code

Read this before writing or reviewing a plan.

## Behaviour and existing coverage

Choose evidence for each behaviour the change adds or alters, by test file and test name.
Extend existing coverage when it exercises that path.

## Four kinds that name their list first

Require these lists only for the subject the request names and the members the change affects:

- **A class:** an inventory test of those members.
- **Outside output:** real captured fixtures, their capture commands, and only the fields the code reads.
- **Timed UI state:** the affected states and events, with tests for those transitions.
- **A shared shape:** its affected producers and consumers, with their tests.

Place each needed list before the implementation task.

## What the plan reviewer asks for

Reject missing evidence for changed behaviour and missing required lists.
Treat an unnecessary test or list as extra work, not a condition of approval.
A promise to write a required list later does not supply it.

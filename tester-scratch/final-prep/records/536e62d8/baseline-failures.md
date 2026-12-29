# Both command remainder failures also occur on main

The github_intake failure at536e62d8 is exactly the own main-db1544a5 failure: lane/db1544a5/logs/fz.log2133-2135 reports github_callers_test.go438, the same one-minute wait for the GitHub intake to handle and acknowledge the merged pull request, FAIL60.01s at2838. In both runs the following github_intake_ci_results row passes in0.01s. The fixture and delivery directory are unchanged between536and currentmain0d96bd3e0125782a022e0cae9ad1ede678e35a84. Existing independent record dispatch://INFRA-3570/comment/5ea26833-6679-4b33-9667-df7026e66f62 gives five failures on main3cdc0742 and distinguishes an inferred zero counted GitHub read from an observed missing ack. This tester makes no stronger causal claim.

The production settings failure names the missing optional DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE fixture assignment. Its declaration and fixture are main's; the implementer has a one-line fixture repair. Reviewer2008771 and architect9ca10a07 identify it on the tree's main-fault list since#13801.

No rerun was made to confirm either observed failure. Source tracing stopped once exact existing baseline evidence was read.536command remainder remains51pass/2knownmainfail, never53pass. These are not observed unmet outbox requirements.

main: 1
2: split in two by the words 'restore each reader alone': 2.1 the role's shim reader alone, 2.2 the pod's launcher reader alone.
2.2: TestProjectReleaseTakesEachPodOfTheProject stays green with the launcher reader alone (its rig records only reads through a role's shim); TestProjectReleaseDeletesEligiblePodsWithoutWorkspaceInspection, in the check's map, counts the launcher call in the dry run and in the release while the deletions pass.
3: split in two by the words 'break each unfinished-task hold separately': 3.1 the hold of an agent in a declared wait (LEGION-212), 3.2 the hold of an agent between turns (LEGION-213). Both mutants are in projectReleaser.holds, the release's own path.
4: the patch suppresses the delete of every eligible pod (the runtime is told not to act while the daemon records the pod deleted); the subtest names each surviving Sandbox.

# v-restored-turn notes

- Each fault has its own patch and its own failing assertion. No patch serves two fault numbers.
- 2.patch (plugin.go refreshPlugin): the StateWorking hold is removed. It also turns the other two in-turn subtests red (Resume calls before the turn ends, no relaunch held).
- 3.patch (table.go afterTurn): the held relaunch is cleared and refreshPlugin is not called. It turns both subtests that assert the relaunch after the turn ends red.
- The names of the subtests of faults 2 and 3 hold a comma, and the subtests field is comma-separated, so the rows of faults 2 and 3 name the top-level test (subtests -). The Expect line of each patch names the assertion of its subtest: for fault 2 the claim that is relaunched while its worker runs a turn, for fault 3 the state idle in place of launching after the turn ends.

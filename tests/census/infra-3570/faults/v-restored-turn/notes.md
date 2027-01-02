# v-restored-turn notes

- Each fault has its own patch and its own failing assertion. No patch serves two fault numbers.
- 2.patch (plugin.go refreshPlugin): the StateWorking hold is removed. It also turns the other two in-turn subtests red (Resume calls before the turn ends, no relaunch held).
- 3.patch (table.go afterTurn): the held relaunch is cleared and refreshPlugin is not called. It turns both subtests that assert the relaunch after the turn ends red.
- The rows of faults 2 and 3 name their subtests whole. Each name holds a comma followed by "_", which the runner keeps in the name.

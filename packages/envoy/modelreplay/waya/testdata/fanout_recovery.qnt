// -*- mode: Bluespec; -*-
// The history of module wayARecovery for the real start of a slice, its loop and its pass over old mail. It counts its
// steps in `turn`, which is no variable of the model. The log loses its end, and the mailboxes every copy above the
// resume point 3. U goes on by the lists that stand, M's old mail is made again from its mark, a message takes the lost
// number 7, and the lost lists come back at 8 and 9.
module recoveryRouted {
  import wayARecovery.answer from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.initMain from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.passStep from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.placeWrite from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.publish from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.recover from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.resolve from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.sliceStep from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.takeover from "../../../../../tests/models/way-a/way_a_recovery"
  import wayARecovery.writeBack from "../../../../../tests/models/way-a/way_a_recovery"

  var turn: int

  action init: bool = all { turn' = 0, initMain }

  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, recover },
      all { turn == 1, placeWrite },
      all { turn == 2, takeover },
      all { turn == 3, answer },
      all { turn == 4, resolve },
      all { turn == 5, answer },
      all { turn == 6, sliceStep },
      all { turn == 7, resolve },
      all { turn == 8, sliceStep },
      all { turn == 9, resolve },
      all { turn == 10, sliceStep },
      all { turn == 11, passStep },
      all { turn == 12, passStep },
      all { turn == 13, passStep },
      all { turn == 14, publish },
      all { turn == 15, resolve },
      all { turn == 16, sliceStep },
      all { turn == 17, passStep },
      all { turn == 18, writeBack },
      all { turn == 19, resolve },
      all { turn == 20, sliceStep },
      all { turn == 21, resolve },
      all { turn == 22, sliceStep },
    },
  }
}

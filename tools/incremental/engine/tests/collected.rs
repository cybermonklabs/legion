//! WORK IN PROGRESS: designed, not written. No test is in this file yet.
//!
//! `collect` between runs of units that rest on no earlier run (`older` 0). After each run, and at each moment of a
//! collection, the files on the disk are what runs from nothing leave: one output of each unit, with what it reads now.
//!
//! The design:
//! - A project with inputs `in/a` to `in/d` (texts 0 to 2) and a script `cfg/uN` for each of `u0` to `u3`: which inputs it
//!   reads and the place of its output, `x` or `y`. `u0` and `u1` keep their output at `x`, as nearly every stage of a
//!   pipeline does; `u2` and `u3` move it between `x` and `y`. `u0` and `u2` ask what is answered for all (as `answers` in the
//!   tests of the clean-up), so their records are stated anew. `w` needs `u0` and reads its output.
//! - A run takes away all of `out/uN` and writes `out/uN/PLACE` with the unit, its letters and the texts that it read. What a
//!   run from nothing leaves is computed from the inputs alone.
//! - Each step changes one input, one script, the answer for all or the version of the plug-in, or goes back to an earlier
//!   world (one time in three). Sometimes `out` is taken away before the run, so that results are put back. The record files
//!   get random ages: now, 30 h, 60 h, 10 days, 40 days.
//! - Modes, one per seed: no `collect` (40 steps, so that a unit has more than LOOKED_AT records); `collect(0, 1 to 3)`;
//!   `collect(30 days, 1)`, `(30 days, 2)`, `(30 days, 3)`; and a control by hand.
//! - Each collection is watched with inotify (`steps`, as in the tests of the clean-up). Each moment of it is copied into a
//!   store of its own, and all units are settled there in the world of now and in an earlier one, with `out` as it was or
//!   empty. The project and the store are put back afterwards.
//! - The files in `out` are compared with what runs from nothing leave. A file of `u2` or `u3` at its other place, as a run
//!   of it once wrote it, with all else right, is the known case (`Engine::of_others` knows only the records that it reads):
//!   counted apart. Any other difference fails the test.
//! - Controls: by hand, the record file that names the output that is on the disk is removed, where a newer record of the unit
//!   has the other place; the known case has to be found. With the planted fault 9df5b15df0f (`decide::holds`), another
//!   difference has to be found. And a guard: kept, put back, stated anew, removed by a collection, and more than LOOKED_AT
//!   records, each at least once, else the test says that it shows nothing.
#![allow(missing_docs)]

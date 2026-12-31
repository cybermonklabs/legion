//! `World::has` says that an output has its content from a look that the run keeps and from what was read of the file with
//! that stamp, with no read. Somebody writes the output after that look, in the same turn: that run gives the unit out
//! with what he wrote, and the next run, with a look of its own, puts the output back.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::Verdict;
use std::fs;
use std::thread::sleep;
use std::time::Duration;

fn later() {
    sleep(Duration::from_millis(60));
}

#[test]
fn an_output_written_after_the_look_that_kept_its_unit_is_put_back_by_the_next_run() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/a", "made");
        with_path(done(name, Vec::new()), "text", "out/a")
    };
    let units = vec![unit("a")];
    let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    later();
    {
        let mut engine = scratch.engine(&mut plugin);
        engine.share_looks();
        let verdicts = engine.hold(&units).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Keep { .. }]), "{verdicts:?}");
        // After the look of `hold`, in the same turn.
        fs::write(scratch.path("out/a"), "MADE").unwrap();
        let given = engine.give("a").unwrap();
        let now = fs::read_to_string(scratch.path("out/a")).unwrap();
        // What the kept look does in this run: it is no assertion, as a fresh look here is no fault either.
        eprintln!("in the turn of the write: given {given:?}, `out/a` holds {now:?}");
        engine.close().unwrap();
    }
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(
        matches!(ends["a"], End::Restored(_) | End::Ran(..)),
        "WRONG KEEP: the run after the write kept `a` with `out/a` as somebody wrote it: {ends:?}"
    );
    assert_eq!(scratch.read("out/a"), "made", "{ends:?}");
}

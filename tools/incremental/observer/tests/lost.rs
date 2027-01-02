//! Calls that a signal could end, in a file of their own: the processes here outlive the one that started them. With two
//! recorders in one program nobody can tell of which work such an orphan is, so a unit of another test would have it as its own. For the
//! same reason each shape has a program of its own.

mod common;

use common::{Scratch, Worker};

/// The one call that a process makes in a unit comes just when signals come to it, and the process has its handler from another
/// one, which waits, has ended, or is another program by then. The call is never ended, and so no record lacks anything.
#[test]
fn a_signal_ends_no_call_of_a_process_that_has_its_handler_from_another_one() {
    let shapes = ["stays", "rested", "thread", "below", "left", "replaced"];
    let all: Vec<_> =
        shapes.iter().flat_map(|shape| [vec![], vec![observer::PLUG_IN.to_owned()]].map(|it| (shape, it))).collect();
    let test = "a_signal_ends_no_call_of_a_process_that_has_its_handler_from_another_one";
    let Some(which) = common::each_alone(test, all.len()) else { return };
    let (shape, accepted) = &all[which];
    let mut ended = Vec::new();
    for _ in 0..30 {
        let scratch = Scratch::new("only-one-lost");
        let mut settings = common::settings(&scratch.at);
        settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
        settings.mark = Some(scratch.at.join("marks"));
        settings.accepted = accepted.clone();
        let mut worker = Worker::start(&[common::program(env!("CARGO_BIN_EXE_toy-worker"))], &scratch.at, &settings);
        let starts = format!("starts {} loses {shape} said", common::program(env!("CARGO_BIN_EXE_odd")));
        let mut gaps = |unit: &str, orders: [&str; 4]| {
            for order in orders {
                assert_eq!(worker.ask(order), "ok", "{shape}: {order}");
            }
            // At its end, as the engine does: what a process does that goes on after that counts for every unit.
            worker.watched.seen(unit, &[], &[]).gaps
        };
        let one = gaps("one", ["begin one", &starts, "ask it", "end one"]);
        let two = gaps("two", ["begin two", "read a.txt", "ask-the-last it", "end two"]);
        worker.end();
        let said = std::fs::read_to_string(scratch.at.join("said")).expect("it says that");
        let is_named = [one, two].concat().iter().any(|gap| gap.starts_with("signal: "));
        if !said.is_empty() || is_named {
            ended.push((said, is_named));
        }
    }
    assert!(ended.is_empty(), "{shape}, {accepted:?}: {} of 30: {:?}", ended.len(), ended.first());
}

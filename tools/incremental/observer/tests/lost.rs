//! Lost calls, in a file of their own: the processes here outlive the one that started them. With two recorders in one program
//! nobody can tell of which work such an orphan is, so a unit of another test would have it as its own.

mod common;

use common::{Scratch, Worker};

/// The one call that a process makes in a unit is lost, and then it ends. So the recorder has seen no call of it in the
/// unit, of some of these processes it never saw any, and `/proc` has nothing of them any more. Where another unit is open
/// in the same process, it is a gap of that one too.
#[test]
fn a_lost_call_is_a_gap_of_its_unit_also_where_it_was_the_only_one_of_its_process() {
    if !observer::can_notify() {
        return println!("not tried: no signal ends a call that a tracer watches");
    }
    let mut silent = Vec::new();
    for (shape, accepted, beside) in ["stays", "rested", "thread", "below", "left", "replaced"]
        .iter()
        .flat_map(|shape| [vec![], vec![observer::PLUG_IN.to_owned()]].map(|accepted| (shape, accepted)))
        .flat_map(|(shape, accepted)| ["", "begin three"].map(|beside| (shape, accepted.clone(), beside)))
    {
        let try_it = || {
            let scratch = Scratch::new("only-one-lost");
            let mut settings = common::settings(&scratch.at);
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(scratch.at.join("marks"));
            settings.accepted = accepted.clone();
            let mut worker = Worker::start(&[env!("CARGO_BIN_EXE_toy-worker")], &scratch.at, &settings);
            let starts = format!("starts {} loses {shape} said", env!("CARGO_BIN_EXE_odd"));
            let mut gaps = |unit: &str, orders: [&str; 4]| {
                for order in orders.iter().filter(|order| !order.is_empty()) {
                    assert_eq!(worker.ask(order), "ok", "{shape}: {order}");
                }
                // At its end, as the engine does: what a process does that goes on after that counts for every unit.
                worker.watched.seen(unit, &[], &[]).gaps
            };
            let one = gaps("one", ["begin one", &starts, "ask it", "end one"]);
            let two = gaps("two", ["begin two", beside, "ask-the-last it", "end two"]);
            let three = if beside.is_empty() { two.clone() } else { gaps("three", ["end three", "", "", ""]) };
            worker.end();
            let was_ended = std::fs::read_to_string(scratch.at.join("said")).expect("it says that") == "ended";
            was_ended.then_some((one, two, three))
        };
        let (one, two, three) = std::iter::repeat_with(try_it).take(200).flatten().next().expect("a call was lost");
        let is_named = |gaps: &[String]| gaps.iter().any(|gap| gap.starts_with("signal: one ended a call"));
        if !is_named(&two) || !is_named(&three) || is_named(&one) {
            silent.push((shape, accepted, one, two, three));
        }
    }
    assert!(silent.is_empty(), "not named, or for the wrong unit: {silent:#?}");
}

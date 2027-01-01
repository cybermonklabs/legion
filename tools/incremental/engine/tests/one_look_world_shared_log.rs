//! A log that two units append to, each in each of its runs, as stages append to a log that others write too. The
//! plug-in answers for each unit whether it may write the log, as Pivot does for a file that a stage opened to append,
//! and that answer rests on the right to write the log. What either unit writes moves the log's times and changes no
//! right. So once both ran, nothing starts again: the third run keeps both. Where content that somebody writes counted
//! as a change of the right, a unit would start for the other one's write, and its own write would start the other one.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Answer, Asked, Complete, Full, Given, Question};
use std::fs;
use std::io::Write as _;

#[test]
fn one_look_world_a_log_that_two_units_append_to_starts_nothing_in_the_third_run() {
    if unsafe { libc::geteuid() } == 0 {
        println!("not tried: root may write what nobody may");
        return;
    }
    let scratch = Scratch::new();
    scratch.write("log", "");
    let at = scratch.path("log");
    let question = own("may_write", "log");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "may_write" => {
            let may = fs::OpenOptions::new().append(true).open(&at).is_ok();
            let rests_on = vec![Question::May("log".to_owned(), "write".to_owned())];
            let answer = Some(Answer::Found(if may { "yes" } else { "refused" }.to_owned()));
            Given::Full(Full { answer, rests_on, complete: Complete::Yes, ..full() })
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut log = fs::OpenOptions::new().append(true).open(&at).unwrap();
        writeln!(log, "{name}").unwrap();
        done(name, vec![Asked::Got(question.clone(), Answer::Found("yes".to_owned()))])
    };
    let mut plugin = Closures::new(vec![unit("u"), unit("v")], answer, run);
    let mut ends = Vec::new();
    for _ in 0..3 {
        before_a_load();
        ends.push(scratch.drive(&mut plugin));
    }
    let written = fs::read_to_string(&at).unwrap();
    println!("{ends:?}\nthe log: {written:?}");
    let ran = |end: &End| matches!(end, End::Ran(..));
    let lines = written.lines().filter(|line| matches!(*line, "u" | "v")).count();
    assert!(
        ends[0].len() == 2 && ends[0].values().all(ran) && lines >= 2,
        "UNKNOWN: the scene was not made: both units run first and write the log: {ends:?}, {written:?}"
    );
    assert!(
        ends[2].values().all(|end| *end == KEPT),
        "NEEDLESS START: a unit starts in the third run, though only content was written to the log that both may \
         write: {ends:?}"
    );
}

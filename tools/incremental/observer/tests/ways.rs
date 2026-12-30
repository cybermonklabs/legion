//! A record has the same questions whichever way the recorder watched, and also where it began in the middle of a run to trace
//! a process for its signals. A question that is missing would keep a result that does not hold any more.

mod common;

use common::{Lists, Scratch, Worker};
use observer::{Settings, Way};
use std::collections::BTreeSet;
use std::ffi::OsString;

/// Every question of a run with its answer, and the gaps.
fn record(words: &[&str], way: Way) -> (BTreeSet<String>, Vec<String>) {
    let scratch = Scratch::new("ways");
    std::fs::create_dir(scratch.at.join("below")).unwrap();
    let command: Vec<OsString> = [env!("CARGO_BIN_EXE_odd")].iter().chain(words).map(OsString::from).collect();
    let settings =
        Settings { root: scratch.at.clone(), way, variables: vec!["PATH".to_owned()], ..common::settings(&scratch.at) };
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    let mut watched = observer::start(&command, &scratch.at, &env, &settings, false).expect("it starts");
    assert_eq!(watched.wait().expect("it ends"), 0);
    let seen = watched.whole(&[]);
    (common::all(&seen).iter().map(|fact| format!("{fact:?}")).collect(), seen.gaps)
}

fn ways() -> Vec<Way> {
    if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] }
}

/// It asks before the recorder traces it, while that begins, and after it.
#[test]
fn a_process_that_is_traced_from_the_middle_of_a_run_loses_no_question() {
    let names: Vec<String> = (0..5)
        .flat_map(|at| (0..500).map(move |n| format!("\"across-{at}-{n}\"")))
        .chain(["before", "after", "below/in-another-directory", "below/child"].map(|name| format!("\"{name}\"")))
        .collect();
    let alike = record(&["moves", "restart"], ways()[0]);
    let mut bad = Vec::new();
    for way in ways() {
        for handler in ["restart", "0"] {
            for round in 0..20 {
                let now = record(&["moves", handler], way);
                let lost: Vec<_> = names.iter().filter(|name| !now.0.iter().any(|fact| fact.contains(*name))).collect();
                let fewer: Vec<_> = alike.0.difference(&now.0).collect();
                let more: Vec<_> = now.0.difference(&alike.0).collect();
                if round == 0 {
                    println!("{way:?}, handler {handler}: {} questions, gaps {:?}", now.0.len(), now.1);
                }
                if !(lost.is_empty() && fewer.is_empty() && more.is_empty() && now.1.is_empty()) {
                    let few =
                        |all: &[&String]| (all.len(), all.iter().take(2).map(|one| (*one).clone()).collect::<Vec<_>>());
                    bad.push(format!(
                        "{way:?}, handler {handler}, round {round}: of {} names lost {:?}, fewer {:?}, more {:?}, gaps {:?}",
                        names.len(),
                        few(&lost),
                        few(&fewer),
                        few(&more),
                        now.1
                    ));
                }
            }
        }
    }
    println!("{} of {} runs differ: {:#?}", bad.len(), ways().len() * 40, bad.iter().step_by(7).collect::<Vec<_>>());
    assert!(bad.is_empty());
}

/// The whole record of each unit of a worker is the same by either way. That the work may begin in its directory is one of its
/// answers.
#[test]
fn a_unit_has_the_same_questions_by_either_way() {
    let mut bad = Vec::new();
    for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
        let mut by_way: Vec<Vec<BTreeSet<String>>> = Vec::new();
        for way in ways() {
            let scratch = Scratch::new("ways-unit");
            for name in ["early.txt", "a.txt", "b.txt"] {
                scratch.write(name, name);
            }
            let mut settings = common::settings(&scratch.at);
            settings.way = way;
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(scratch.at.join("marks"));
            settings.accepted = accepted.clone();
            let mut worker = Worker::start(&[env!("CARGO_BIN_EXE_toy-worker")], &scratch.at, &settings);
            assert_eq!(worker.ask("read early.txt"), "ok");
            let mut lists = Lists::default();
            let mut units = Vec::new();
            for (unit, file) in [("one", "a.txt"), ("two", "b.txt")] {
                for order in ["begin", "read", "list", "run", "end"] {
                    let what = match order {
                        "read" => file,
                        "list" => ".",
                        "run" => "/bin/true",
                        _ => unit,
                    };
                    assert_eq!(worker.ask(&format!("{order} {what}")), "ok", "{order} {what}");
                }
                let seen = worker.watched.seen(unit, &[], &[]);
                let facts: BTreeSet<String> = lists.all(&seen).iter().map(|fact| format!("{fact:?}")).collect();
                let has = facts.iter().any(|fact| fact.contains("May(\".\", \"run\")"));
                println!(
                    "{way:?}, {accepted:?}, unit {unit}: {} questions, may begin {has}, gaps {:?}",
                    facts.len(),
                    seen.gaps
                );
                if !has || !seen.gaps.is_empty() {
                    bad.push(format!("{way:?}, {accepted:?}, unit {unit}: may begin {has}, gaps {:?}", seen.gaps));
                }
                units.push(facts);
            }
            worker.end();
            by_way.push(units);
        }
        for other in &by_way[1..] {
            for (unit, (one, other)) in by_way[0].iter().zip(other).enumerate() {
                let (fewer, more): (Vec<_>, Vec<_>) =
                    (one.difference(other).collect(), other.difference(one).collect());
                println!(
                    "{accepted:?}, unit {unit}: by trace {} questions fewer {fewer:?}, {} more {more:?}",
                    fewer.len(),
                    more.len()
                );
                if !(fewer.is_empty() && more.is_empty()) {
                    bad.push(format!("{accepted:?}, unit {unit}: by trace fewer {fewer:?}, more {more:?}"));
                }
            }
        }
    }
    assert!(bad.is_empty(), "{bad:#?}");
}

/// The work begins in its directory before any unit does. That counts for each unit. Where the client answers for a program that
/// only hands out the work, it is a use of that program, and a unit of another process does not have it.
#[test]
fn that_the_work_may_begin_is_a_use_of_the_program_that_hands_it_out() {
    for way in ways() {
        for accepts in [false, true] {
            let scratch = Scratch::new("ways-beside");
            let mut settings = common::settings(&scratch.at);
            settings.way = way;
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(scratch.at.join("marks"));
            settings.accepted = if accepts { vec![observer::PLUG_IN.to_owned()] } else { Vec::new() };
            let mut worker = Worker::start(&[env!("CARGO_BIN_EXE_toy-worker")], &scratch.at, &settings);
            assert_eq!(worker.ask("begins one"), "ok");
            worker.ask("ask end");
            let seen = worker.watched.seen("one", &[], &[]);
            let has =
                |facts: &[observer::Fact]| facts.iter().any(|fact| format!("{fact:?}").contains("May(\".\", \"run\")"));
            let (unit, beside) = (has(&common::all(&seen)), has(&worker.watched.beside()));
            println!(
                "{way:?}, the client answers {accepts}: the unit has it {unit}, beside the units {beside}, gaps {:?}",
                seen.gaps
            );
            assert_eq!((unit, beside), (!accepts, accepts), "{way:?}");
            worker.end();
        }
    }
}

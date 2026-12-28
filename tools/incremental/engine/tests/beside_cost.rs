//! What the list beside a record costs, on a project shaped as the Go plug-in has it: 284 units of one test program, 9,837
//! questions of its code, and beside each unit about 2,509 of them that it could have used and did not, most of them the same
//! for all units. Run it with `cargo test --release --test beside_cost -- --ignored --nocapture`.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{Now, status};
use incremental::file::write_records;
use incremental::message::{Asked, Beside, Complete, Given, Question, Unit};
use incremental::store::{Maker, Record};
use std::time::{Duration, Instant};

const UNITS: usize = 284;
const QUESTIONS: usize = 9837;
/// The questions beside every unit.
const CORE: usize = 2000;

fn name(unit: usize) -> String {
    format!("Test{unit}")
}

fn code(number: usize) -> Question {
    own("code", &format!("example.com/cistore.decl{number}"))
}

/// The answer to a question of the code: a digest.
fn digest(number: usize) -> String {
    format!("{:064x}", (number as u128 + 1).wrapping_mul(0x9e37_79b9_7f4a_7c15_f39c_c060_5ced_c835))
}

/// The code that a unit ran.
fn asked(unit: usize) -> Vec<usize> {
    (0..300).map(|step| CORE + (unit * 53 + step * 17) % (QUESTIONS - CORE)).collect()
}

/// The code that a unit could have run, the last first: all of the core, and from 100 to 919 more of its own.
fn beside(unit: usize) -> Vec<usize> {
    let more = 100 + (unit * 37 % UNITS) * 819 / (UNITS - 1);
    let mut all: Vec<usize> = (0..CORE).chain((0..more).map(|step| CORE + (unit * 131 + step * 7) % (QUESTIONS - CORE))).collect();
    all.sort_unstable();
    all.dedup();
    all.reverse();
    all
}

fn number_of(question: &Question) -> usize {
    let Question::Own(_, of) = question else { panic!("{question:?}") };
    of.trim_start_matches("example.com/cistore.decl").parse().unwrap()
}

struct Measured {
    open: Duration,
    decide: Duration,
    beside: Duration,
    asked: usize,
}

/// Runs the project twice, and then decides about all units so many times, each time with a new engine.
fn measure(scratch: &Scratch, with_beside: bool, rounds: usize) -> Vec<Measured> {
    scratch.write("cistore.test", "the program");
    let unit = |unit: usize| Unit { asker: Some("cistore.test".to_owned()), ..common::unit(&name(unit)) };
    let units: Vec<Unit> = (0..UNITS).map(unit).collect();
    let answer = |asker: Option<&str>, question: &Question| -> Given {
        match question {
            Question::Own(kind, _) if kind == "program" => layer("1", &[file("cistore.test")]),
            Question::Own(kind, _) if kind == "code" && asker.is_none() => by_asker(),
            Question::Own(kind, _) if kind == "code" => {
                layer(&digest(number_of(question)), &[own("program", asker.unwrap())])
            }
            _ => yes(question),
        }
    };
    let run = |unit: &str| {
        let number: usize = unit.trim_start_matches("Test").parse().unwrap();
        let got = |number: usize| got(code(number), &digest(number));
        let mut ran = done(unit, asked(number).into_iter().map(got).collect());
        if with_beside {
            let asked: Vec<Asked> = beside(number).into_iter().map(got).collect();
            ran.beside = Some(Beside { asked, complete: Complete::Yes });
        }
        ran
    };
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    let second = scratch.drive(&mut plugin);
    assert!(second.values().all(|end| *end == KEPT), "{second:?}");
    let mut all = Vec::new();
    for _ in 0..rounds {
        let began = Instant::now();
        let mut engine = scratch.engine(&mut plugin);
        let open = began.elapsed();
        let began = Instant::now();
        let now = status(&mut engine, &[]).unwrap();
        let decide = began.elapsed();
        assert!(now.values().all(|now| matches!(now, Now::Holds(_))), "{now:?}");
        let asked = engine.counts().asked;
        let began = Instant::now();
        let besides = engine.beside(now.keys().map(String::as_str)).unwrap();
        let beside = began.elapsed();
        let asked = engine.counts().asked - asked;
        assert!(besides.units.values().all(|one| one.changed.is_empty() && one.gap.is_none()));
        assert_eq!(besides.units.len(), if with_beside { UNITS } else { 0 });
        all.push(Measured { open, decide, beside, asked });
    }
    all
}

fn median<T: Ord + Copy>(mut all: Vec<T>) -> T {
    all.sort_unstable();
    all[all.len() / 2]
}

#[test]
#[ignore = "a measurement: run it in a release build"]
fn the_list_beside_a_record_costs_little() {
    let (with, without) = (Scratch::new(), Scratch::new());
    let rounds = 7;
    let measured = measure(&with, true, rounds);
    let plain = measure(&without, false, rounds);
    // The bytes of a list in a file of all records: what the file loses without it.
    let store = with.store();
    let records: Vec<Record> = (0..UNITS).map(|unit| (*store.records(&name(unit))[0]).clone()).collect();
    let maker = Maker::default();
    let whole = write_records(&store.facts, &maker, 0, &records).1.len();
    let mut lists = Vec::with_capacity(UNITS);
    let mut counts = Vec::with_capacity(UNITS);
    for unit in 0..UNITS {
        let mut less = records.clone();
        counts.push(less[unit].beside.take().unwrap().notes.len());
        lists.push(whole - write_records(&store.facts, &maker, 0, &less).1.len());
    }
    let bare: Vec<Record> = records.iter().map(|record| Record { beside: None, ..record.clone() }).collect();
    let bare = write_records(&store.facts, &maker, 0, &bare).1.len();
    let size = |scratch: &Scratch| -> u64 {
        let files = std::fs::read_dir(scratch.store_dir().join("records")).unwrap();
        files.map(|file| file.unwrap().metadata().unwrap().len()).sum()
    };
    let (median_list, most_list) = (median(lists.clone()), *lists.iter().max().unwrap());
    println!("questions beside a unit, as stored: median {}, most {}", median(counts.clone()), counts.iter().max().unwrap());
    println!("bytes of the list of one unit in a file of all {UNITS} records: median {median_list}, most {most_list}");
    println!("one file of all records: {whole} bytes with the lists, {bare} without; {} bytes per unit for the lists", (whole - bare) / UNITS);
    println!("the records in the store: {} bytes with the lists, {} without", size(&with), size(&without));
    let ms = |time: Duration| time.as_secs_f64() * 1000.0;
    for (what, all) in [("with the lists", &measured), ("without", &plain)] {
        let open = median(all.iter().map(|one| one.open).collect());
        let decide = median(all.iter().map(|one| one.decide).collect());
        let beside = median(all.iter().map(|one| one.beside).collect());
        let asked = median(all.iter().map(|one| one.asked).collect());
        println!(
            "{what}: open {:.1} ms, decide {:.1} ms, beside {:.1} ms ({:.2} % of the decision), {asked} questions asked of the plug-in for it",
            ms(open),
            ms(decide),
            ms(beside),
            100.0 * ms(beside) / ms(decide)
        );
    }
    for one in &measured {
        println!("  round: open {:.1} ms, decide {:.1} ms, beside {:.1} ms", ms(one.open), ms(one.decide), ms(one.beside));
    }
    assert!(most_list < 10_000, "{most_list} bytes");
}

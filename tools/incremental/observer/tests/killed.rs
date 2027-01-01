//! A process of the work is killed in the middle of a call that changes something. The kernel never makes that call then, so what is there
//! is no doing of the work. What somebody else does there next is one more thing that the work sees, and the record has to say so.

mod common;

use common::{Scratch, Worker};
use observer::{Ask, Got, Settings, Way};
use std::fs;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::Path;
use std::time::{Duration, Instant};

const DOINGS: [&str; 8] = ["chmod", "unlink", "rename", "truncate", "write", "creat", "mkdir", "symlink"];

fn ways() -> Vec<Way> {
    if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] }
}

/// Whether nobody has done this in this directory yet.
fn is_as_it_was(what: &str, dir: &Path) -> bool {
    let file = dir.join("f");
    match what {
        "chmod" => fs::metadata(&file).unwrap().permissions().mode() & 0o111 == 0,
        "creat" | "mkdir" | "symlink" => fs::symlink_metadata(dir.join("g")).is_err(),
        _ => fs::read(&file).is_ok_and(|text| text == b"old"),
    }
}

/// Somebody who is not of the work does it then.
fn does(what: &str, dir: &Path) {
    let (file, other) = (dir.join("f"), dir.join("g"));
    match what {
        "chmod" => fs::set_permissions(&file, fs::Permissions::from_mode(0o755)),
        "unlink" | "rename" => fs::remove_file(&file),
        "truncate" | "write" => fs::write(&file, "new"),
        "creat" => fs::write(&other, "new"),
        "mkdir" => fs::create_dir(&other),
        _ => symlink("f", &other),
    }
    .unwrap();
}

/// What became of the calls that the kernel never made, and after which somebody else did the same.
struct Found {
    never_made: usize,
    /// How many of these the record names as a gap.
    named: usize,
    /// Of how many it has only what was there before, with no word more.
    silent: usize,
    /// How many it names that the kernel made.
    needless: usize,
}

fn killed(what: &str, many: usize, later: u64, way: Way) -> Found {
    let scratch = Scratch::new("killed");
    let dir = |number: usize| scratch.at.join(format!("d{number}"));
    for number in 0..many {
        fs::create_dir(dir(number)).unwrap();
        fs::write(dir(number).join("f"), "old").unwrap();
    }
    // As it is before anybody comes to it.
    let ask = |number: usize| match what {
        "creat" | "mkdir" | "symlink" => Ask::Link(format!("d{number}/g")),
        _ => Ask::File(format!("d{number}/f")),
    };
    let looks = common::run(&scratch.at, &common::settings(&scratch.at), "cat d0/f; [ -L d0/g ]; :").1;
    let before = common::asked(&common::all(&looks), &ask(0)).expect("it looks there");
    let settings = Settings { way, variables: vec!["PATH".to_owned()], ..common::settings(&scratch.at) };
    let words = [common::program(env!("CARGO_BIN_EXE_odd")), "killed", what, &many.to_string(), &later.to_string()];
    let mut worker = Worker::start(&words, &scratch.at, &settings);
    let mut never_made = Vec::new();
    for number in 0..many {
        assert_eq!(worker.hear(), number.to_string());
        if is_as_it_was(what, &dir(number)) {
            does(what, &dir(number));
            never_made.push(number);
        }
        worker.says("on");
    }
    assert_eq!(worker.watched.wait().unwrap(), 0);
    let seen = worker.watched.whole(&[]);
    let facts = common::all(&seen);
    let is_named = |number: usize| {
        let names = [format!(" d{number}/f: "), format!(" d{number}/g: ")];
        seen.gaps.iter().any(|gap| names.iter().any(|name| gap.contains(name)))
    };
    let has_only_old = |number: usize| common::asked(&facts, &ask(number)).is_none_or(|got: Got| got == before);
    let (named, other): (Vec<usize>, Vec<usize>) = never_made.iter().partition(|number| is_named(**number));
    Found {
        never_made: never_made.len(),
        named: named.len(),
        silent: other.into_iter().filter(|number| has_only_old(*number)).count(),
        needless: (0..many).filter(|number| !never_made.contains(number) && is_named(*number)).count(),
    }
}

#[test]
fn what_a_process_was_to_change_that_was_killed_in_its_call_is_not_the_works_own() {
    // More of them where a person wants to know how seldom one is missed.
    let many = std::env::var("KILLED_CALLS").map_or(100, |many| many.parse().unwrap());
    let mut wrong = Vec::new();
    for way in ways() {
        for what in DOINGS {
            // Where the recorder is fast, a whole round can pass in which nobody was killed while it had the call. And where the machine
            // has much to do, a process starts only after a while, so each round waits longer than the one before, and then from the
            // start again. Under `ptrace` the recorder has a move for so short a time that only one round of about ten hits it.
            let until = Instant::now() + Duration::from_secs(300);
            let rounds = (0..).take_while(|round| *round < 20 || Instant::now() < until);
            let mut rounds = rounds.map(|round| killed(what, many, 5 << (round % 6), way));
            let shows = rounds.find(|found| found.named + found.silent != 0);
            let Some(Found { never_made, named, silent, needless }) = shows else {
                panic!("{what}, {way:?}: none was killed in its call, so this shows nothing");
            };
            println!(
                "{what}, {way:?}: of {many} never made {never_made}, named {named}, silent {silent}; needless {needless}"
            );
            // A process can be killed just when the kernel makes its call. Then the record may name one too many.
            if silent != 0 {
                wrong.push(format!("{what}, {way:?}: silent {silent}, needless {needless}"));
            }
        }
    }
    assert!(wrong.is_empty(), "of {many} calls each: {wrong:?}");
}

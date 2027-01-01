//! What a program says under the recorder and without it, where signals come to it.

use super::common;
use observer::{Settings, Way};
use std::ffi::OsString;
use std::io::Read;
use std::sync::LazyLock;
use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};
use std::time::Duration;

static ODD: LazyLock<&str> = LazyLock::new(|| common::program(env!("CARGO_BIN_EXE_odd")));

/// The ways in which a signal comes to a process. The program counts the looks that one ended.
const HEARD: [&str; 17] = [
    "kill",
    "tgkill",
    "rt_sigqueueinfo",
    "pidfd_send_signal",
    "first-of-a-thread",
    "no-more-again",
    "setitimer",
    "ready",
    "ready-by-another",
    "child",
    "child-by-another",
    "child-by-clone3",
    "child-stops",
    "child-is-traced",
    "parent-ends",
    "terminal",
    "early",
];

/// What a program says and how it ends, and the gaps of its record that are about signals.
pub type Said = (String, i32, Vec<String>);

/// The longest that a run may take, far more than any of them needs.
const WITHIN: Duration = Duration::from_secs(40);

/// What a run says that did not end by then.
const NO_END: &str = "IT DID NOT END";

/// What a program says without the recorder, or watched in this way. The calls in `blind` pass unseen. A run that does not end
/// says that.
pub fn said(words: &[&str], way: Way, blind: &[i64]) -> Said {
    let (say, all) = std::sync::mpsc::channel();
    let (words, blind): (Vec<String>, _) = (words.iter().map(|word| (*word).to_owned()).collect(), blind.to_vec());
    std::thread::spawn(move || say.send(run(&words, way, &blind)));
    all.recv_timeout(WITHIN).unwrap_or_else(|_| (NO_END.to_owned(), -1, Vec::new()))
}

fn run(words: &[String], way: Way, blind: &[i64]) -> Said {
    static NUMBER: AtomicUsize = AtomicUsize::new(0);
    let place =
        std::env::temp_dir().join(format!("observer-said-{}-{}", std::process::id(), NUMBER.fetch_add(1, SeqCst)));
    std::fs::create_dir_all(&place).unwrap();
    std::fs::write(place.join("there"), "").unwrap();
    let words = words.iter().map(|word| OsString::from(word.replace("{d}", place.to_str().unwrap())));
    let command: Vec<OsString> = [OsString::from(*ODD)].into_iter().chain(words).collect();
    let command = if command[1] == "sh" { [vec!["/bin/sh".into()], command[2..].to_vec()].concat() } else { command };
    let settings = Settings { root: place.clone(), way, blind: blind.to_vec(), ..Settings::default() };
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    let mut watched = observer::start(&command, &place, &env, &settings, true).expect("it starts");
    let (to, mut from) = watched.pipes().expect("its pipes");
    drop(to);
    let mut text = String::new();
    from.read_to_string(&mut text).expect("what it says");
    let ended = watched.wait().expect("it ends");
    let gaps = watched.whole(&[]).gaps.into_iter().filter(|gap| gap.starts_with("signal: ")).collect();
    let _ = std::fs::remove_dir_all(&place);
    (text.trim().to_owned(), ended, gaps)
}

/// Runs each of these so many times in each of these ways, all at once, and gives those that say something else than alone.
pub fn differ(all: &[Vec<&str>], times: usize, ways: &[Way]) -> Vec<String> {
    let mut bad = Vec::new();
    for words in all {
        let alone = said(words, Way::None, &[]);
        if alone.0 == NO_END {
            bad.push(format!("{words:?}: it does not end alone either, so this shows nothing"));
            continue;
        }
        for way in ways {
            // A process has one tracer, so there the program can trace nothing.
            if *way == Way::Trace && words.contains(&"child-is-traced") {
                continue;
            }
            let mut others: Vec<Said> = std::thread::scope(|scope| {
                let all: Vec<_> = (0..times).map(|_| scope.spawn(|| said(words, *way, &[]))).collect();
                all.into_iter().map(|one| one.join().unwrap()).collect()
            });
            others.retain(|now| *now != alone);
            println!("{words:?}, {way:?}: {} of {times} are not {alone:?}: {:?}", others.len(), others.first());
            if let Some(first) = others.first() {
                bad.push(format!("{words:?}, {way:?}: {} of {times} are not {alone:?}: {first:?}", others.len()));
            }
        }
    }
    bad
}

/// A signal ends no look that it does not end when nobody watches. Each way of watching has a program of its own for this, since it is
/// the longest of these tests.
pub fn a_signal_ends_no_look(way: Way) {
    let ended = ["1", "2", "14", "15", "40"].map(|signal| vec!["ended", "0", signal]);
    // A child of the shell ends while it looks. It takes what it hears for the answer, and does not ask again.
    let line = "at=0 no=0; while [ $at -lt 400 ]; do (:) & for n in 1 2 3 4 5 6; do [ -e \"$1/there\" ] || no=$((no + 1)); done; \
                wait; at=$((at + 1)); done; echo $no";
    let all: Vec<Vec<&str>> = HEARD
        .map(|from| vec!["hears", from])
        .into_iter()
        .chain(ended)
        .chain([vec!["sh", "-c", line, "sh", "{d}"]])
        .collect();
    let bad = differ(&all, 24, &[way]);
    assert!(bad.is_empty(), "{bad:#?}");
}

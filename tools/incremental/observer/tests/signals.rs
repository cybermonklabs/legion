//! A run under the recorder gives what the same run gives without it, also where signals come.
//!
//! The kernel holds a call until the recorder takes it, and a signal could end it then. A look that says `EINTR` never comes
//! when nobody watches, and a program takes it for an answer ([`observer`]'s `guard`).

use observer::{Settings, Way};
use std::ffi::OsString;
use std::io::Read;
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};
use std::time::{Duration, Instant};

const ODD: &str = env!("CARGO_BIN_EXE_odd");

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

/// Waits that a signal ends, or not, also when nobody watches.
const WAITS: [&str; 9] =
    ["a named pipe", "a lock", "a pause", "a sleep", "events", "events and a signal", "a stop", "its end", "its death"];

/// What a program says and how it ends, and the gaps of its record that are about signals.
type Said = (String, i32, Vec<String>);

/// The longest that a run may take, far more than any of them needs.
const WITHIN: Duration = Duration::from_secs(40);

/// What a program says without the recorder, or watched in this way. The calls in `blind` pass unseen. A run that does not end
/// says that.
fn said(words: &[&str], way: Way, blind: &[i64]) -> Said {
    let (say, all) = std::sync::mpsc::channel();
    let (words, blind): (Vec<String>, _) = (words.iter().map(|word| (*word).to_owned()).collect(), blind.to_vec());
    std::thread::spawn(move || say.send(run(&words, way, &blind)));
    all.recv_timeout(WITHIN).unwrap_or_else(|_| ("IT DID NOT END".to_owned(), -1, Vec::new()))
}

fn run(words: &[String], way: Way, blind: &[i64]) -> Said {
    static NUMBER: AtomicUsize = AtomicUsize::new(0);
    let place =
        std::env::temp_dir().join(format!("observer-said-{}-{}", std::process::id(), NUMBER.fetch_add(1, SeqCst)));
    std::fs::create_dir_all(&place).unwrap();
    std::fs::write(place.join("there"), "").unwrap();
    let words = words.iter().map(|word| OsString::from(word.replace("{d}", place.to_str().unwrap())));
    let command: Vec<OsString> = [OsString::from(ODD)].into_iter().chain(words).collect();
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

/// Runs each of these so many times in each way, eight side by side, and gives those that say something else than alone.
fn differ(all: &[Vec<&str>], times: usize) -> Vec<String> {
    let ways = if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] };
    let mut bad = Vec::new();
    for words in all {
        let alone = said(words, Way::None, &[]);
        for way in &ways {
            // A process has one tracer, so there the program can trace nothing.
            if *way == Way::Trace && words.contains(&"child-is-traced") {
                continue;
            }
            let (next, others) = (AtomicUsize::new(0), Mutex::new(Vec::new()));
            std::thread::scope(|scope| {
                for _ in 0..8 {
                    scope.spawn(|| {
                        while next.fetch_add(1, SeqCst) < times {
                            let now = said(words, *way, &[]);
                            if now.1 == -1 {
                                next.store(times, SeqCst); // one is enough, and each takes long
                            }
                            if now != alone {
                                others.lock().unwrap().push(now);
                            }
                        }
                    });
                }
            });
            let others = others.into_inner().unwrap();
            println!("{words:?}, {way:?}: {} of {times} are not {alone:?}: {:?}", others.len(), others.first());
            if let Some(first) = others.first() {
                bad.push(format!("{words:?}, {way:?}: {} of {times} are not {alone:?}: {first:?}", others.len()));
            }
        }
    }
    bad
}

#[test]
fn a_signal_ends_no_look_that_it_does_not_end_when_nobody_watches() {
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
    let bad = differ(&all, 24);
    assert!(bad.is_empty(), "{bad:#?}");
}

#[test]
fn a_wait_ends_by_a_signal_as_when_nobody_watches() {
    let bad = differ(&WAITS.map(|what| vec!["waits-for", what, "{d}/it"]), 8);
    assert!(bad.is_empty(), "{bad:#?}");
}

/// The planted fault: the recorder does not see that a handler is set. Then a signal ends a look, and the tests above see that.
#[test]
fn without_the_guard_a_signal_ends_a_look() {
    if !observer::can_notify() {
        return println!("not tried: no signal ends a call that a tracer watches");
    }
    // The second one sets its handler while signals come already.
    for words in [&["ended", "0", "14"][..], &["hears", "early"]] {
        let alone = said(words, Way::None, &[]).0;
        let ended = (0..100).map(|_| said(words, Way::Notify, &[13 /* rt_sigaction */]).0).find(|now| *now != alone);
        println!("{words:?} without the guard: {ended:?}, and {alone:?} alone");
        assert!(ended.is_some(), "{words:?}: no look was ended, so the tests above say nothing");
    }
}

/// The end of a process is heard once, by whoever waits for it first, and then nobody waits for it again. The quickest of five,
/// so that a busy machine does not count.
#[test]
fn a_run_ends_as_soon_as_its_process_has_ended() {
    let ways =
        if observer::can_notify() { vec![Way::None, Way::Notify, Way::Trace] } else { vec![Way::None, Way::Trace] };
    for way in ways {
        for words in [["sh", "-c", ":"], ["sh", "-c", "trap : ALRM"]] {
            let took = |_| {
                let start = Instant::now();
                assert_eq!(said(&words, way, &[]).1, 0);
                start.elapsed()
            };
            let quickest = (0..5).map(took).min().unwrap();
            println!("{words:?}, {way:?}: {quickest:?}");
            assert!(quickest < Duration::from_millis(900), "{words:?}, {way:?}: {quickest:?}");
        }
    }
}

/// Threads that ask all the time leave the others their turn: the first thread of this program ends it after 20 ms.
#[test]
fn a_thread_gets_its_turn_beside_many_that_ask_all_the_time() {
    for way in if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] } {
        for _ in 0..10 {
            let start = Instant::now();
            let how = said(&["ends-asking", "64"], way, &[]).1;
            println!("64 threads ask, {way:?}: {how:?} after {:?}", start.elapsed());
            assert!(how == 0 && start.elapsed() < Duration::from_secs(5), "{way:?}: {how} after {:?}", start.elapsed());
        }
    }
}

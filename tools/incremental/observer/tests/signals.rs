//! A run under the recorder gives what the same run gives without it, also where signals come.
//!
//! The kernel holds a call until the recorder takes it, and a signal could end it then. A look that says `EINTR` never comes
//! when nobody watches, and a program takes it for an answer ([`observer`]'s `guard`).

mod common;
mod heard;

use heard::{differ, said};
use observer::Way;
use std::time::{Duration, Instant};

/// Waits that a signal ends, or not, also when nobody watches.
const WAITS: [&str; 17] = [
    "a named pipe",
    "a lock",
    "a pause",
    "a sleep",
    "events",
    "events and a signal",
    "events and two signals",
    "events beside signals",
    "a semaphore beside signals",
    "a signal beside signals",
    "a stop",
    "its end",
    "its death",
    "a message",
    "a queue",
    "a semaphore",
    "standard error",
];

/// The ways in which this machine lets the recorder watch.
fn ways() -> Vec<Way> {
    if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] }
}

/// `signals_traced` has the same for the other way.
#[test]
fn a_signal_ends_no_look_that_it_does_not_end_when_nobody_watches() {
    if !observer::can_notify() {
        return println!("not tried: this machine has no such way of watching");
    }
    heard::a_signal_ends_no_look(Way::Notify);
}

#[test]
fn a_wait_ends_by_a_signal_as_when_nobody_watches() {
    let bad = differ(&WAITS.map(|what| vec!["waits-for", what, "{d}/it"]), 8, &ways());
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
    for way in ways() {
        for _ in 0..10 {
            let start = Instant::now();
            let how = said(&["ends-asking", "64"], way, &[]).1;
            println!("64 threads ask, {way:?}: {how:?} after {:?}", start.elapsed());
            assert!(how == 0 && start.elapsed() < Duration::from_secs(5), "{way:?}: {how} after {:?}", start.elapsed());
        }
    }
}

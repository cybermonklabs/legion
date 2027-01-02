//! The system gives no more threads once the work runs. It is a program of its own, since it refuses them to all of this process.

mod common;
#[path = "common/refused_threads.rs"]
mod refused_threads;

use common::{Scratch, free, settings};
use observer::{Settings, Watched, Way};
use refused_threads::{NONE, WERE, refused, refused_but_for};
use std::ffi::OsString;
use std::fs::File;
use std::io::{BufRead, BufReader, Write};
use std::os::fd::AsRawFd;
use std::sync::atomic::Ordering::SeqCst;
use std::sync::{Mutex, MutexGuard};

fn alone() -> MutexGuard<'static, ()> {
    static ALONE: Mutex<()> = Mutex::new(());
    ALONE.lock().unwrap_or_else(|held| held.into_inner())
}

fn start(scratch: &Scratch, way: Way, line: &str) -> Watched {
    let line = ["/bin/sh", "-c", line].map(OsString::from);
    let env = [("PATH".to_owned(), OsString::from("/usr/bin:/bin"))];
    let settings = Settings { way, variables: vec!["PATH".to_owned()], ..settings(&scratch.at) };
    observer::start(&line, &scratch.at, &env, &settings, true).unwrap()
}

/// The next line that the work writes. A call that nobody answers holds it for good.
fn hear(from: &mut BufReader<File>) -> String {
    let mut poll = libc::pollfd { fd: from.get_ref().as_raw_fd(), events: libc::POLLIN, revents: 0 };
    assert_eq!(unsafe { libc::poll(&raw mut poll, 1, 20_000) }, 1, "the work stands still");
    let mut said = String::new();
    from.read_line(&mut said).unwrap();
    said
}

/// The recorder traces only a process that sets such a handler, and one that asks for an address. The thread for that comes with the
/// first of these calls, which the kernel holds until it is answered. On a busy machine the recorder also asks for a thread that only
/// serves beside the others, and where it is refused that one the record has nothing to say. So no record names more than were refused,
/// and among some records is one that names them all.
#[test]
fn a_call_that_needs_one_more_thread_goes_on_without_it_and_the_record_says_so() {
    if !observer::can_notify() {
        return println!("not tried: the work is traced from its start, by a thread that is there");
    }
    let _alone = alone();
    let mut all = Vec::new();
    while all.len() < 20 {
        let (named, refused) = goes_on_without_a_thread();
        assert!(
            (1..=refused).contains(&named),
            "{named} handlers are in the record, and {refused} threads were refused"
        );
        all.push((named, refused));
        if named == refused {
            return;
        }
    }
    panic!("no record names each thread that was refused: {all:?}");
}

/// Gives for how many handlers the record says that nobody traces their process, and how many threads the recorder was refused for
/// them.
fn goes_on_without_a_thread() -> (usize, usize) {
    let (scratch, one, two) = (Scratch::new("no-tracer"), free(), free());
    let odd = common::program(env!("CARGO_BIN_EXE_odd"));
    let line = format!("read x; trap : USR1; {odd} bind {one}; read x; trap : USR2; {odd} bind {two}; read x");
    let before = WERE.load(SeqCst);
    // From before the start on: the shell sets the first handlers before it reads a line.
    let mut watched = refused_but_for(|| start(&scratch, Way::Notify, &line));
    let (mut to, from) = watched.pipes().unwrap();
    let mut from = BufReader::new(from);
    to.write_all(b"\n").unwrap();
    let said = hear(&mut from);
    NONE.store(false, SeqCst);
    assert!(said.contains("Ok"), "{said}");
    // By `bind`, and by `listen`, which names no address. The rest are the handlers that the shell sets.
    let handlers = WERE.load(SeqCst) - before - 2;
    assert!(handlers > 0, "the thread was there before");
    // Now there are threads again.
    to.write_all(b"\n").unwrap();
    let said = hear(&mut from);
    assert!(said.contains("Ok"), "{said}");
    drop(to);
    watched.wait().unwrap();
    let mut gaps = watched.whole(&[]).gaps;
    gaps.sort();
    let nobody =
        |of: &str| format!("network: {of}: nobody could see whether the work got the address that it asks for");
    let signal = gaps.pop().unwrap_or_default();
    assert_eq!(gaps, [nobody(&one.to_string()), nobody("a socket without an address")], "and {signal}");
    let times = signal.strip_prefix("signal: one can end a call of a process that the recorder may not trace");
    let times = times.unwrap_or_else(|| panic!("{signal}"));
    let named = if times.is_empty() { Some(1) } else { count(times) };
    (named.unwrap_or_else(|| panic!("{signal}")), handlers)
}

/// The number in " (3 times)".
fn count(times: &str) -> Option<usize> {
    times.strip_prefix(" (")?.strip_suffix(" times)")?.parse().ok()
}

/// At the end the recorder looks at each path again, on several threads where there are many.
#[test]
fn a_record_is_the_same_where_a_thread_that_looks_again_is_refused() {
    let _alone = alone();
    let scratch = Scratch::new("no-looker");
    std::fs::create_dir(scratch.at.join("in")).unwrap();
    (0..3000).for_each(|n| std::fs::write(scratch.at.join(format!("in/{n}")), "").unwrap());
    let record = |after: usize, many: usize| {
        let mut watched = start(&scratch, Way::Either, "for f in in/*; do [ -s $f ]; done; [ -e none ]");
        watched.wait().unwrap();
        let (seen, was) = refused(after, many, || watched.whole(&[]));
        assert_eq!(seen.gaps, Vec::<String>::new(), "{was} are refused after {after}");
        (common::all(&seen), was)
    };
    let (all, _) = record(0, 0);
    assert!(all.len() > 3000, "{}", all.len());
    let mut after = 0;
    while record(after, 1) != (all.clone(), 0) {
        assert_eq!(record(after, 1), (all.clone(), 1), "thread {after} is refused");
        after += 1;
    }
    let has_many = std::thread::available_parallelism().is_ok_and(|many| many.get() > 1);
    assert_eq!(after > 1, has_many, "{after}");
    assert_eq!(record(0, usize::MAX), (all, after), "each is refused");
}

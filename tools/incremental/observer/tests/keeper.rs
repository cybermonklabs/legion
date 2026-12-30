//! Whatever ends the program that uses the recorder, nothing of the work stays: not what ignores the first signal, and not what left
//! its parent, its group and its session.

mod common;

use common::Scratch;
use observer::{Settings, Watched, Way};
use std::ffi::OsString;
use std::io::Read;
use std::path::Path;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

/// Each way to start a work: watched in both ways and not at all, with the session of this process and with one of its own.
fn ways() -> impl Iterator<Item = (Way, bool)> {
    let all =
        [Way::None, Way::Trace, Way::Notify].into_iter().filter(|way| *way != Way::Notify || observer::can_notify());
    all.flat_map(|way| [(way, true), (way, false)])
}

fn start(scratch: &Path, line: &str, way: Way, terminal: bool) -> Watched {
    let settings = Settings { way, terminal, ..common::settings(scratch) };
    let words = ["/bin/sh", "-c", line].map(OsString::from);
    let path = std::env::var_os("PATH").unwrap();
    observer::start(&words, scratch, &[("PATH".into(), path)], &settings, true).unwrap()
}

/// A work of five processes that go on for ten minutes, each of which writes its number first: one that does what it is asked, one
/// that ignores it, one that has left its parent and its session, one that has done so and ignores it, and the first one, which
/// tidies up when it is asked to end.
const WORK: &str = r#"
says='echo $$ >> pids; exec sleep 600'
sh -c "$says" &
(trap '' INT TERM HUP; sh -c "$says" &)
setsid sh -c "sh -c '$says' & :"
(trap '' INT TERM HUP; setsid sh -c "sh -c '$says' & :")
trap 'echo tidy > tidy; exit 3' INT
echo $$ >> pids
while :; do sleep 0.05; done
"#;

/// The numbers of the five, once all are there.
fn numbers(at: &Path) -> Vec<i32> {
    let begin = Instant::now();
    loop {
        let said = std::fs::read_to_string(at.join("pids")).unwrap_or_default();
        let all: Vec<i32> = said.lines().filter_map(|line| line.parse().ok()).collect();
        if all.len() == 5 {
            return all;
        }
        assert!(begin.elapsed() < Duration::from_secs(60), "the work did not start: {said:?}");
        std::thread::sleep(Duration::from_millis(2));
    }
}

fn is_there(pid: &i32) -> bool {
    unsafe { libc::kill(*pid, 0) == 0 }
}

/// Those that are still there after this time, and when the last of the others went.
fn left(all: &[i32], within: Duration) -> (Vec<i32>, Duration) {
    let begin = Instant::now();
    while all.iter().any(is_there) && begin.elapsed() < within {
        std::thread::sleep(Duration::from_millis(5));
    }
    (all.iter().copied().filter(is_there).collect(), begin.elapsed())
}

/// The program that uses the recorder, where this test program is started again as one.
fn be_the_client(at: &Path) -> ! {
    let named = |name: &str| std::env::var(name).unwrap();
    let way = [Way::None, Way::Trace, Way::Notify].into_iter().find(|way| format!("{way:?}") == named("KEEPER_WAY"));
    let mut work = start(at, WORK, way.unwrap(), named("KEEPER_TERMINAL") == "true");
    work.wait().unwrap();
    std::process::exit(0)
}

/// `kill -9` and what the kernel does where the memory is full, and Ctrl-C for a program that does nothing about it.
#[test]
fn nothing_of_the_work_outlives_the_program_that_started_it() {
    if let Some(at) = std::env::var_os("KEEPER_AT") {
        be_the_client(Path::new(&at));
    }
    let scratch = Scratch::new("outlives");
    let mut came = Vec::new();
    for (way, terminal) in ways() {
        for signal in [libc::SIGKILL, libc::SIGINT] {
            let at = scratch.at.join(format!("{way:?}-{terminal}-{signal}"));
            std::fs::create_dir(&at).unwrap();
            let mut client = Command::new(std::env::current_exe().unwrap());
            client.args(["--exact", "nothing_of_the_work_outlives_the_program_that_started_it", "--nocapture"]);
            client
                .env("KEEPER_AT", &at)
                .env("KEEPER_WAY", format!("{way:?}"))
                .env("KEEPER_TERMINAL", terminal.to_string());
            let mut client = client.stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
            let all = numbers(&at);
            assert!(all.iter().all(is_there));
            unsafe { libc::kill(client.id().cast_signed(), signal) };
            client.wait().unwrap();
            // Two seconds on a machine that has time. On one that has none it ends later, and it ends all the same.
            let (left, took) = left(&all, Duration::from_secs(120));
            for pid in &left {
                unsafe { libc::kill(*pid, libc::SIGKILL) };
            }
            // Once the recorder is gone, each call that it was to see fails, so only a work that nobody watched can still tidy up.
            let is_tidy = way != Way::None || at.join("tidy").exists();
            println!("{way:?}, terminal {terminal}, signal {signal}: {} left after {took:?}", left.len());
            came.push(((way, terminal, signal), left.len(), is_tidy));
        }
    }
    let wrong: Vec<_> = came.iter().filter(|(_, left, is_tidy)| *left > 0 || !is_tidy).collect();
    assert!(!came.is_empty() && wrong.is_empty(), "{wrong:#?}");
}

/// What a client does that hears of Ctrl-C itself: the work has two seconds to tidy up, and is watched meanwhile.
#[test]
fn a_work_that_is_asked_to_end_can_tidy_up_and_all_of_it_is_gone_then() {
    let scratch = Scratch::new("asked");
    for (way, terminal) in ways() {
        let at = scratch.at.join(format!("{way:?}-{terminal}"));
        std::fs::create_dir(&at).unwrap();
        let mut work = start(&at, WORK, way, terminal);
        let (all, begin) = (numbers(&at), Instant::now());
        work.interrupt();
        let left: Vec<&i32> = all.iter().filter(|pid| is_there(pid)).collect();
        assert_eq!((left, at.join("tidy").exists()), (Vec::new(), true), "{way:?}, terminal {terminal}");
        println!("{way:?}, terminal {terminal}: {:?}", begin.elapsed());
        assert_eq!(work.wait().unwrap(), 3, "{way:?}, terminal {terminal}: what the first one says at its end");
    }
}

/// Nobody waits the two seconds where nothing of the work ignores the signal. A machine that is busy can take that long once.
#[test]
fn a_work_that_does_what_it_is_asked_costs_no_wait() {
    let scratch = Scratch::new("obeys");
    for (way, terminal) in ways() {
        let took = || {
            let mut said = [0; 8];
            let mut work = start(&scratch.at, "echo is there; exec sleep 600", way, terminal);
            work.pipes().unwrap().1.read_exact(&mut said).unwrap();
            let begin = Instant::now();
            work.interrupt();
            let took = begin.elapsed();
            assert_eq!(work.wait().unwrap(), 128 + libc::SIGINT);
            took
        };
        assert!((0..5).any(|_| took() < Duration::from_millis(1500)), "{way:?}, terminal {terminal}");
    }
}

#[test]
fn all_of_the_work_is_gone_when_the_client_has_ended_it() {
    let scratch = Scratch::new("ended");
    for (way, terminal) in ways() {
        let at = scratch.at.join(format!("{way:?}-{terminal}"));
        std::fs::create_dir(&at).unwrap();
        let mut work = start(&at, WORK, way, terminal);
        let (all, begin) = (numbers(&at), Instant::now());
        work.kill();
        assert_eq!(all.iter().filter(|pid| is_there(pid)).count(), 0, "{way:?}, terminal {terminal}");
        assert!(!at.join("tidy").exists(), "nobody was asked");
        println!("{way:?}, terminal {terminal}: {:?}", begin.elapsed());
        assert_eq!(work.wait().unwrap(), 128 + libc::SIGKILL);
    }
}

/// The work can send a signal to its parent. Without the recorder that is the client, and with it the process that sees to its end.
#[test]
fn a_work_that_ends_its_parent_ends_itself_and_leaves_nothing() {
    let scratch = Scratch::new("parent");
    for (way, terminal) in ways().filter(|(way, _)| *way != Way::None) {
        let at = scratch.at.join(format!("{way:?}-{terminal}"));
        std::fs::create_dir(&at).unwrap();
        let line =
            WORK.replace("while :; do", "while [ ! -e go ]; do").trim_end().to_owned() + "; kill -9 $PPID; sleep 600";
        let mut work = start(&at, &line, way, terminal);
        let all = numbers(&at);
        std::fs::write(at.join("go"), "").unwrap();
        assert_eq!(work.wait().unwrap(), 128 + libc::SIGKILL, "{way:?}, terminal {terminal}");
        let (left, _) = left(&all, Duration::from_secs(5));
        assert_eq!(left, Vec::<i32>::new(), "{way:?}, terminal {terminal}");
    }
}

/// A signal that is not from the client is none for the one that sees to the end of the work.
#[test]
fn a_work_that_asks_its_parent_to_end_goes_on() {
    let scratch = Scratch::new("asks-its-parent");
    for (way, terminal) in ways() {
        let mut work = start(&scratch.at, "kill -INT $PPID; kill -TERM $PPID; sleep 0.2; exit 4", way, terminal);
        assert_eq!(work.wait().unwrap(), 4, "{way:?}, terminal {terminal}");
    }
}

/// The kernel ties a process to the thread that made its parent, and that thread can have done its part long before the work has.
#[test]
fn a_work_goes_on_after_the_thread_that_started_it() {
    let scratch = Scratch::new("thread");
    for (way, terminal) in ways().filter(|(way, _)| *way != Way::Trace) {
        let begin = || start(&scratch.at, "read x; echo $x; exit 5", way, terminal);
        let mut work = std::thread::scope(|scope| scope.spawn(begin).join()).unwrap();
        std::thread::sleep(Duration::from_millis(100));
        let (mut to, mut from) = work.pipes().unwrap();
        std::io::Write::write_all(&mut to, b"still there\n").unwrap();
        drop(to);
        let mut said = String::new();
        from.read_to_string(&mut said).unwrap();
        assert_eq!((said.as_str(), work.wait().unwrap()), ("still there\n", 5), "{way:?}, terminal {terminal}");
    }
}

/// The client can hold much memory and change it while a work is there. Then it pays for no page twice, since the process beside the
/// work has given its copy back.
#[test]
fn the_process_beside_the_work_holds_none_of_the_memory_of_the_client() {
    let scratch = Scratch::new("memory");
    let much = vec![1_u8; 64 << 20];
    for (way, terminal) in ways() {
        let mut work = start(&scratch.at, "echo $PPID; exec sleep 600", way, terminal);
        let mut from = std::io::BufReader::new(work.pipes().unwrap().1);
        let mut parent = String::new();
        std::io::BufRead::read_line(&mut from, &mut parent).unwrap();
        // What it has alone or together with this process, without the program and its libraries.
        let holds = || {
            let said = std::fs::read_to_string(format!("/proc/{}/status", parent.trim())).unwrap();
            let line = said.lines().find_map(|line| line.strip_prefix("RssAnon:")).unwrap().to_owned();
            line.trim().trim_end_matches(" kB").parse::<usize>().unwrap()
        };
        let begin = Instant::now();
        while holds() > 4096 && begin.elapsed() < Duration::from_secs(5) {
            std::thread::sleep(Duration::from_millis(1));
        }
        assert!(holds() <= 4096, "{way:?}, terminal {terminal}: it holds {} KiB", holds());
        work.kill();
    }
    assert_eq!(much.iter().map(|byte| usize::from(*byte)).sum::<usize>(), 64 << 20);
}

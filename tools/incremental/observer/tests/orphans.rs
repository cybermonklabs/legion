//! Processes that outlive the one that made them, in a file of their own: with two recorders in one program nobody can tell of
//! which work such an orphan is, so a unit of another test would have it as its own. For the same reason one test waits for the
//! other one here.

mod common;

use common::{Lists, Scratch, Worker, files};
use observer::Settings;
use std::io::Write;
use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant};

fn alone() -> MutexGuard<'static, ()> {
    static ALONE: Mutex<()> = Mutex::new(());
    ALONE.lock().unwrap_or_else(|held| held.into_inner())
}

/// A worker that takes orders, with files to read.
fn worker(accepted: &[String]) -> (Scratch, Worker) {
    let scratch = Scratch::new("left");
    for name in ["a.txt", "b.txt", "c.txt"] {
        scratch.write(name, name);
    }
    let mut settings = Settings { accepted: accepted.to_vec(), ..common::settings(&scratch.at) };
    settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
    settings.mark = Some(scratch.at.join("marks"));
    let worker = Worker::start(&[common::program(env!("CARGO_BIN_EXE_toy-worker"))], &scratch.at, &settings);
    (scratch, worker)
}

/// A process whose maker has ended has other parents then. It still is of the family that it was of.
#[test]
fn what_an_orphan_does_counts_for_the_family_that_made_it() {
    let _alone = alone();
    let two = format!("/bin/true; {} loses-for 400; read x < c.txt; true", common::program(env!("CARGO_BIN_EXE_odd")));
    let forms = [
        ("the shell goes on in it", "(sleep 0.1; read x < b.txt) &", false),
        ("another program", "/bin/sh -c 'sleep 0.1; read x < b.txt' &", false),
        ("made by an orphan", "( (sleep 0.1; read x < b.txt; true) & ) & ", false),
        ("it outlives its unit", "(sleep 3; read x < b.txt) > /dev/null 2>&1 &", true),
    ];
    for (accepts, (form, made, stays)) in [false, true].iter().flat_map(|accepts| forms.map(|form| (*accepts, form))) {
        let scratch = Scratch::new("orphan");
        let mut settings = common::settings(&scratch.at);
        settings.variables = vec!["PATH".to_owned()];
        settings.mark = Some(scratch.at.join("marks"));
        [("b.txt", "b\n"), ("c.txt", "c\n")].iter().for_each(|(name, what)| drop(scratch.write(name, what)));
        settings.accepted.extend(accepts.then(|| observer::PLUG_IN.to_owned()));
        scratch.write("made", made);
        // The first one waits until nobody can write to it any more, and then for the end of who could.
        for (unit, does) in [("one", "x=$(/bin/sh made); sleep 0.2"), ("two", &two)] {
            let marked =
                format!("test -e $INCREMENTAL_MARK/begin/{unit}; {does}; test -e $INCREMENTAL_MARK/end/{unit}");
            scratch.write(unit, &marked);
        }
        let line = "/bin/sh one & /bin/sh two & wait; echo ok; read stop";
        let mut worker = Worker::start(&["/bin/sh", "-c", line], &scratch.at, &settings);
        assert_eq!(worker.hear(), "ok");
        let mut lists = Lists::default();
        let [one, two] = ["one", "two"].map(|unit| worker.watched.seen(unit, &[], &[]));
        let [of_one, of_two] = [&one, &two].map(|seen| files(&lists.all(seen)).contains(&"b.txt".to_owned()));
        worker.end();
        if stays {
            std::thread::sleep(std::time::Duration::from_secs(4)); // the next one would have it as its own
        }
        // A signal can have come to the shells of the first one.
        let gaps: Vec<_> = one.gaps.iter().filter(|gap| !gap.starts_with("signal: ")).collect();
        assert_eq!(gaps.len(), usize::from(stays), "{form}, {accepts}: {gaps:?}");
        assert!(gaps.iter().all(|gap| gap.contains("left the process")), "{form}, {accepts}: {gaps:?}");
        assert_eq!(of_one, !stays, "{form}, {accepts}");
        if accepts {
            assert_eq!(two.gaps, Vec::<String>::new(), "{form}");
        }
        assert_eq!(of_two, !stays && !accepts, "{form}, {accepts}");
    }
}

#[test]
fn a_file_that_an_orphan_holds_at_the_look_is_not_of_the_start() {
    let _alone = alone();
    let holds = &["begin one", "orphan a.txt", "ready one", "orphan-ends", "end one"];
    let held = &["begin one", "orphan a.txt", "orphan-ends", "ready one", "end one"];
    let mut bad = Vec::new();
    let plug_in = || vec![observer::PLUG_IN.to_owned()];
    // Without that, what an orphan uses can count for everybody, and then it is of no start either way.
    for (accepted, orders, wants) in [(vec![], holds, &[][..]), (plug_in(), holds, &[]), (plug_in(), held, &["a.txt"])]
    {
        let (scratch, mut worker) = worker(&accepted);
        for order in orders {
            assert_eq!(worker.ask(order), "ok", "{order}");
        }
        let at_start = worker.watched.at_start("one", &[scratch.at.join("a.txt")]);
        if at_start != wants {
            bad.push(format!("{accepted:?}, {orders:?}: {at_start:?}"));
        }
        worker.end();
    }
    assert_eq!(bad, Vec::<String>::new());
}

/// A process that marked the begin of a unit ends without its end mark, and leaves another one running.
#[test]
fn what_an_unended_unit_left_running_counts_for_every_later_one() {
    let _alone = alone();
    // The one that stays makes a first call while its parent is there, and goes on when it is told to.
    let calls = "(test -e first; read y < c.txt; : > called; read x < go; read x < a.txt; : > done) &
        until test -e called; do :; done";
    // This one makes none, but it has what its parent read.
    let is_quiet = "exec 3<> go; read y < c.txt; (read x <&3; read x < a.txt; : > done) &";
    let mut bad = Vec::new();
    for (name, stays) in [("it makes calls", calls), ("it is quiet", is_quiet)] {
        for accepted in [vec![], vec![observer::PLUG_IN.to_owned()]] {
            let (scratch, mut worker) = worker(&accepted);
            let crash = scratch.write("crash", &format!("#!/bin/sh\ntest -e $INCREMENTAL_MARK/begin/one\n{stays}\n"));
            std::fs::set_permissions(crash, PermissionsExt::from_mode(0o755)).unwrap();
            let go = std::ffi::CString::new(scratch.at.join("go").as_os_str().as_encoded_bytes()).unwrap();
            assert_eq!(unsafe { libc::mkfifo(go.as_ptr(), 0o600) }, 0);
            assert_eq!(worker.ask("run ./crash"), "ok");
            assert_eq!(worker.ask("begin two"), "ok");
            let by = Instant::now() + Duration::from_secs(20);
            let until = |is_so: &dyn Fn() -> bool, what: &str| {
                while !is_so() {
                    assert!(Instant::now() < by, "{name}, {accepted:?}: {what}");
                    std::thread::sleep(Duration::from_millis(1));
                }
            };
            // Without a wait there, so that a process that is gone is no wait without end here.
            let go = || std::fs::File::options().write(true).custom_flags(libc::O_NONBLOCK).open(scratch.at.join("go"));
            until(&|| go().is_ok_and(|mut go| go.write_all(b"\n").is_ok()), "nobody waits for the word to go on");
            until(&|| scratch.at.join("done").exists(), "it did not go on");
            for order in ["read b.txt", "end two"] {
                assert_eq!(worker.ask(order), "ok", "{order}");
            }
            let mut lists = Lists::default();
            let two = files(&lists.all(&worker.watched.seen("two", &[], &[])));
            for file in ["a.txt", "c.txt"] {
                if !two.contains(&file.to_owned()) {
                    bad.push(format!("{name}, {accepted:?}: {file} is not in {two:?}"));
                }
            }
            worker.end();
        }
    }
    assert_eq!(bad, Vec::<String>::new());
}

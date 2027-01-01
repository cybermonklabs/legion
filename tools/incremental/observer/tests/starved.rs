//! A recorder that may open no more files, in a file of its own: the limit is one of the whole program.

mod common;

use common::{Scratch, Worker};
use observer::{Settings, Way};

/// Lets this process open files only below this number. Gives the limit that it had.
fn limit(files: libc::rlim_t) -> libc::rlim_t {
    let mut limit = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    assert_eq!(unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut limit) }, 0);
    let had = std::mem::replace(&mut limit.rlim_cur, files);
    assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &raw const limit) }, 0);
    had
}

/// The work sets a handler that lets a signal end its calls, and just then the recorder can not see which threads it has. So nobody
/// guards it, and nobody knows what else was missed.
#[test]
fn a_look_that_the_recorder_lost_is_in_the_record() {
    if !observer::can_notify() {
        return println!("not tried: only a call that waits for the recorder needs the guard");
    }
    for starves in [false, true] {
        let scratch = Scratch::new("starved");
        let settings = Settings { way: Way::Notify, ..common::settings(&scratch.at) };
        let mut worker =
            Worker::start(&[common::program(env!("CARGO_BIN_EXE_odd")), "handles-when-told"], &scratch.at, &settings);
        assert_eq!(worker.hear(), "ready");
        let had = starves.then(|| limit(0));
        let said = worker.ask("now");
        had.map(limit);
        assert_eq!(said, "done");
        assert_eq!(worker.ask_or_end("end"), None);
        assert_eq!(worker.watched.wait().expect("it ends"), 0);
        let gaps = worker.watched.whole(&[]).gaps;
        for kind in ["signal: ", "recorder: "] {
            assert_eq!(gaps.iter().any(|gap| gap.starts_with(kind)), starves, "starves: {starves}, {kind}: {gaps:?}");
        }
    }
}

//! A program that uses the recorder starts others too, beside the work. They are its own, and not orphans of the work.

mod common;

use common::{Scratch, Worker};
use std::process::Command;
use std::sync::atomic::{AtomicBool, Ordering::SeqCst};

/// While work is watched, begins and ends, this program hears how each child of its own ended, and no unit left one running.
#[test]
fn another_child_of_this_program_is_not_of_the_work() {
    let is_over = AtomicBool::new(false);
    let (mut gaps, mut lost) = (Vec::new(), Vec::new());
    let started = std::thread::scope(|scope| {
        let others = scope.spawn(|| {
            let (mut started, mut wrong) = (0, Vec::new());
            while !is_over.load(SeqCst) {
                started += 1;
                match Command::new("/bin/false").status() {
                    Ok(how) if how.code() == Some(1) => {}
                    how => wrong.push(format!("{how:?}")),
                }
            }
            (started, wrong)
        });
        for _ in 0..40 {
            let scratch = Scratch::new("beside");
            let mut settings = common::settings(&scratch.at);
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(scratch.at.join("marks"));
            let mut worker =
                Worker::start(&[common::program(env!("CARGO_BIN_EXE_toy-worker"))], &scratch.at, &settings);
            assert_eq!(worker.ask("begin one"), "ok");
            let mut lasts = Command::new("/bin/sleep").arg("100").spawn().expect("sleep starts");
            // The recorder asks for processes that go on only where the unit started one.
            assert_eq!(worker.ask("run /bin/true"), "ok");
            assert_eq!(worker.ask("end one"), "ok");
            gaps.extend(worker.watched.seen("one", &[], &[]).gaps);
            lasts.kill().expect("it runs");
            worker.end();
            if let Err(error) = lasts.wait() {
                lost.push(error.to_string());
            }
        }
        is_over.store(true, SeqCst);
        let (started, wrong) = others.join().unwrap();
        lost.extend(wrong);
        started
    });
    println!("{started} others: {} not heard {:?}, {} gaps {:?}", lost.len(), lost.first(), gaps.len(), gaps.first());
    assert!(started > 40, "only {started} others were started");
    assert!(lost.is_empty() && gaps.is_empty(), "{lost:?} {gaps:?}");
}

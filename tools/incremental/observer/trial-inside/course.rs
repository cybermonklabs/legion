//! Another unit writes into a file that this unit holds open, and puts the old content back. A trial: it says what it finds.
mod common;

use common::{Lists, Scratch, Worker, settings};
use observer::Ask;

/// Unit `one` opens p.txt and reads it later in this way; unit `two` meanwhile does this to it.
fn course(name: &str, read: &str, two: &str) {
    let scratch = Scratch::new(name);
    let file = scratch.write("p.txt", "old\n");
    std::thread::sleep(std::time::Duration::from_millis(100));
    let one = format!("/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/one; exec 3< p.txt; sleep 0.6; read x {read}; echo $x > got; test -e $INCREMENTAL_MARK/end/one'");
    let two = format!("/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/two; sleep 0.3; {two}; test -e $INCREMENTAL_MARK/end/two'");
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned()];
    settings.mark = Some(scratch.at.join("marks"));
    let mut worker = Worker::start(&["/bin/sh", "-c", &format!("{one} & {two} & wait; echo ok; read stop")], &scratch.at, &settings);
    assert_eq!(worker.hear(), "ok");
    let seen = worker.watched.seen("one", &[], &[]);
    let facts: Vec<_> = Lists::default().all(&seen).into_iter().filter(|(ask, _)| matches!(ask, Ask::File(path) if path == "p.txt")).collect();
    let got = std::fs::read_to_string(scratch.at.join("got")).expect("what it read");
    let now = std::fs::read_to_string(&file).expect("the file");
    println!("COURSE {name}: unit one read {got:?}, the file holds {now:?} now; gaps {:?}; the record says {facts:?}", seen.gaps);
    worker.end();
}

#[test]
fn all() {
    course("nobody-writes", "<&3", ":");
    course("opened-anew-after-the-write", "< p.txt", "echo new > p.txt; sleep 0.6; echo old > p.txt");
    course("held-open-over-the-write", "<&3", "echo new > p.txt; sleep 0.6; echo old > p.txt");
    course("held-open-and-not-put-back", "<&3", "echo new > p.txt");
}

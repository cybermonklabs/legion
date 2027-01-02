//! Another unit writes into a file that this unit holds open, and puts the old content back. What the unit reads through that is in
//! no look that the recorder hears of, and at the end the file is as it was.

mod common;

use common::{Scratch, Worker, settings};
use observer::Raced;

/// Unit `one` opens p.txt and reads it later in this way; unit `two` does this to it in between. Gives what `one` read, what the
/// file holds at the end, with whom `one` raced, and what else its record misses.
fn course(name: &str, read: &str, two: &str) -> (String, String, Vec<Raced>, Vec<String>) {
    let scratch = Scratch::new(name);
    let file = scratch.write("p.txt", "old\n");
    std::thread::sleep(std::time::Duration::from_millis(100));
    let one = format!(
        "/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/one; exec 3< p.txt; sleep 0.6; read x {read}; echo $x > got; \
         test -e $INCREMENTAL_MARK/end/one'"
    );
    let two = format!(
        "/bin/sh -c 'test -e $INCREMENTAL_MARK/begin/two; sleep 0.3; {two}; test -e $INCREMENTAL_MARK/end/two'"
    );
    let mut settings = settings(&scratch.at);
    settings.variables = vec!["PATH".to_owned()];
    settings.mark = Some(scratch.at.join("marks"));
    let both = format!("{one} & {two} & wait; echo ok; read stop");
    let mut worker = Worker::start(&["/bin/sh", "-c", &both], &scratch.at, &settings);
    assert_eq!(worker.hear(), "ok");
    let seen = worker.watched.seen("one", &[], &[]);
    let got = std::fs::read_to_string(scratch.at.join("got")).expect("what it read");
    let now = std::fs::read_to_string(&file).expect("the file");
    worker.end();
    (got, now, seen.raced, seen.gaps)
}

#[test]
fn a_unit_that_holds_a_file_open_raced_with_one_that_writes_there() {
    let none: Vec<String> = Vec::new();
    let with_two = vec![Raced { path: "p.txt".to_owned(), unit: "two".to_owned() }];
    let (old, new) = ("old\n".to_owned(), "new\n".to_owned());
    let back = "echo new > p.txt; sleep 0.6; echo old > p.txt";
    assert_eq!(course("held-nobody-writes", "<&3", ":"), (old.clone(), old.clone(), Vec::new(), none.clone()));
    // Its own record says both contents, but the rule asks for no order.
    assert_eq!(course("held-opened-anew", "< p.txt", back), (new.clone(), old.clone(), with_two.clone(), none.clone()));
    assert_eq!(course("held-open", "<&3", back), (new.clone(), old, with_two.clone(), none));
    let (read, now, raced, _) = course("held-not-put-back", "<&3", "echo new > p.txt");
    assert_eq!((read, now, raced), (new.clone(), new, with_two));
}

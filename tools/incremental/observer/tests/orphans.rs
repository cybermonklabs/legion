//! Processes that outlive the one that made them, in a file of their own: with two recorders in one program nobody can tell of
//! which work such an orphan is, so a unit of another test would have it as its own.

mod common;

use common::{Lists, Scratch, Worker, files};

/// A process whose maker has ended has other parents then. It still is of the family that it was of.
#[test]
fn what_an_orphan_does_counts_for_the_family_that_made_it() {
    let two = format!("/bin/true; {} loses-for 400; read x < c.txt; true", env!("CARGO_BIN_EXE_odd"));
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

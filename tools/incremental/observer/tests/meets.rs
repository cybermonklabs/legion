//! Two threads of one unit make a call each at the same time, and both calls come to one name. The recorder hears of a call before the
//! kernel makes it, so the kernel can make them in another order than the recorder heard them. What the unit saw has to be in its record
//! in either order. Else it is kept over another file that it read.

mod common;

use common::Scratch;
use observer::{Ask, Settings, Way};
use std::collections::{BTreeMap, BTreeSet};

const ROUNDS: usize = 100;
/// So often the work runs at most until both orders came.
const TIMES: usize = 10;

/// What the record says of a directory that the unit gave another name. Then the unit is never kept.
const MOVED: &str = ": the work moved a directory that it did not make";

/// What a unit saw that its record does not name, in all rounds, and how often it saw each. `named` gives for each thing that it can have
/// seen the file that has to be in a question then.
fn not_named(
    shape: &str,
    named: &dyn Fn(&str) -> Vec<&'static str>,
    way: Way,
) -> (Vec<String>, BTreeMap<String, usize>) {
    let scratch = Scratch::new(&format!("meets-{shape}"));
    let dir = scratch.at.join("in");
    for round in 0..ROUNDS {
        let at = dir.join(round.to_string());
        for (name, what) in [("one/f", "1"), ("two/f", "2"), ("a", "a"), ("b", "b")] {
            std::fs::create_dir_all(at.join(name).parent().unwrap()).unwrap();
            std::fs::write(at.join(name), what).unwrap();
        }
        for (name, to) in [("l", "one"), ("ll", "l"), ("new", "two")] {
            std::os::unix::fs::symlink(to, at.join(name)).unwrap();
        }
    }
    let settings = Settings {
        way,
        results: vec![scratch.at.join("said")],
        variables: vec!["PATH".to_owned()],
        ..common::settings(&scratch.at)
    };
    let line =
        format!("{} meets {shape} {} {ROUNDS} > said", common::program(env!("CARGO_BIN_EXE_odd")), dir.display());
    let (ended, seen) = common::run(&scratch.at, &settings, &line);
    assert_eq!(ended, 0, "{shape}");
    let facts = common::all(&seen);
    // A question is about the file to which its path led before the run.
    let asked: BTreeSet<String> = facts
        .iter()
        .filter_map(|(ask, _)| match ask {
            Ask::File(at) | Ask::Link(at) | Ask::Dir(at, _) => {
                Some(at.replace("/ll/", "/one/").replace("/l/", "/one/"))
            }
            _ => None,
        })
        .collect();
    let (mut bad, mut saw) = (Vec::new(), BTreeMap::new());
    for (round, said) in std::fs::read_to_string(scratch.at.join("said")).unwrap().lines().enumerate() {
        *saw.entry(said.to_owned()).or_default() += 1;
        let is_gap = |name: &str| seen.gaps.contains(&format!("moved: in/{round}/{name}{MOVED}"));
        for name in named(said).into_iter().filter(|name| !is_gap(name.split('/').next().unwrap_or_default())) {
            if !asked.contains(&format!("in/{round}/{name}")) {
                bad.push(format!("round {round}: it saw {said:?}, and no question names {name}"));
            }
        }
    }
    // Before the run the directory holds the same in all rounds. What the unit made there itself is no answer to a question about it.
    let held: BTreeSet<String> = facts
        .iter()
        .filter(|(ask, _)| matches!(ask, Ask::Dir(at, _) if at.ends_with("/one")))
        .map(|(_, got)| format!("{got:?}"))
        .collect();
    if held.len() > 1 {
        bad.push(format!("the same directory has {} answers: {held:?}", held.len()));
    }
    // The order is certain, so nothing says that something changed meanwhile.
    let gaps: Vec<_> = seen.gaps.iter().filter(|gap| !gap.ends_with(MOVED)).collect();
    if !gaps.is_empty() {
        bad.push(format!("{} gaps, such as {:?}", gaps.len(), gaps[0]));
    }
    (bad, saw)
}

fn each_is_named(shape: &str, named: &dyn Fn(&str) -> Vec<&'static str>) {
    let ways = if observer::can_notify() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] };
    let mut all = Vec::new();
    for way in ways {
        let mut orders = BTreeSet::new();
        // On a busy machine one of the two threads can come first in each round of a run.
        for _ in 0..TIMES {
            let (bad, saw) = not_named(shape, named, way);
            println!("{shape}, {way:?}: {} of {ROUNDS} are wrong; it saw {saw:?}", bad.len());
            all.extend(bad);
            orders.extend(saw.into_keys());
            if orders.len() > 1 {
                break;
            }
        }
        assert!(orders.len() > 1, "{shape}, {way:?}: the order was always the same, so this shows nothing");
    }
    assert!(all.is_empty(), "{} are wrong: {:#?}", all.len(), &all[..all.len().min(5)]);
}

fn read(said: &str) -> Vec<&'static str> {
    match said {
        "1" => vec!["one/f"],
        "2" => vec!["two/f"],
        _ => Vec::new(),
    }
}

#[test]
fn a_file_that_is_read_through_a_link_while_that_turns() {
    each_is_named("link", &read);
}

#[test]
fn a_file_that_is_read_through_two_links_while_one_turns() {
    each_is_named("links", &read);
}

#[test]
fn a_file_that_is_read_while_another_directory_comes_there() {
    each_is_named("directory", &read);
}

#[test]
fn a_file_that_is_read_through_a_link_while_another_directory_comes_there() {
    each_is_named("behind", &read);
}

#[test]
fn a_file_that_is_read_in_an_open_directory_while_another_one_comes_there() {
    each_is_named("open", &read);
}

#[test]
fn a_file_that_is_read_in_a_directory_that_another_thread_leaves() {
    each_is_named("goes", &read);
}

/// The two calls name the same file by two texts.
#[test]
fn a_file_that_is_read_by_a_second_name_of_its_directory_while_another_one_comes_there() {
    each_is_named("second", &read);
}

/// Another thread of the unit makes a name there. The unit can have seen the directory with it or without it, and the record has the directory
/// without it in both cases, since the next run begins without it.
#[test]
fn a_directory_that_is_listed_while_a_name_comes_there() {
    each_is_named("lists", &|_| vec!["one"]);
}

#[test]
fn a_directory_whose_links_are_counted_while_a_directory_comes_there() {
    each_is_named("counts", &|_| vec!["one"]);
}

/// What is there in the end of `one/f two/f one/g two/g b`.
fn left(said: &str) -> Vec<&str> {
    said.split(' ').collect()
}

#[test]
fn a_file_that_is_removed_through_a_link_while_that_turns() {
    each_is_named("removes", &|said| if left(said)[0] == "1" { vec!["one/f", "two/f"] } else { vec!["one/f"] });
}

#[test]
fn a_file_that_is_made_through_a_link_while_that_turns() {
    each_is_named("makes", &|said| if left(said)[3].is_empty() { vec!["two/g"] } else { vec!["one/g"] });
}

#[test]
fn a_file_that_goes_while_it_is_moved() {
    each_is_named("moves", &|said| if left(said)[4] == "b" { vec!["b"] } else { vec!["a"] });
}

/// What `said` holds after a shell did this in a directory of its own, and the gaps.
fn in_a_shell(name: &str, line: &str) -> (String, Vec<String>) {
    let scratch = Scratch::new(name);
    let settings = Settings { variables: vec!["PATH".to_owned()], ..common::settings(&scratch.at) };
    let (ended, seen) = common::run(&scratch.at, &settings, line);
    assert_eq!(ended, 0, "{line}");
    (std::fs::read_to_string(scratch.at.join("said")).unwrap(), seen.gaps)
}

/// One process waits in a pipe until another one comes to it, whichever is first. Neither of these two calls waits for the other one in the
/// recorder: else the work would stand still.
#[test]
fn two_ends_of_a_pipe_with_a_name_do_not_wait_for_each_other() {
    for line in [
        "mkfifo p; cat p > said & sleep 0.2; echo x > p; wait; rm p",
        "mkfifo p; echo x > p & sleep 0.2; cat p > said; wait; rm p",
        "mkfifo p q; (read a < p; echo $a > q) & (echo x > p; cat q > said) & wait; rm p q",
    ] {
        assert_eq!(in_a_shell("meets-pipe", line), ("x\n".to_owned(), Vec::new()), "{line}");
    }
}

/// Where the earlier call does not end, nobody knows whether it went by the link before that turned. The unit runs again then, so it waits
/// so long only once.
#[test]
fn a_call_that_waits_behind_a_link_that_turns_is_a_gap() {
    let line = "mkdir one two; mkfifo one/p one/q; ln -s one l; ln -s one k; ln -s two m; ln -s two n; \
        cat l/p > said 2>&1 & cat k/q > other 2>&1 & sleep 0.5; mv -T m l; mv -T n k; \
        exec 3<>one/p 4<>one/q; echo x >&3; echo x >&4; exec 3>&- 4>&-; wait; cat other >> said";
    // Where the machine is slow, a reader comes only after its link has turned, and finds nothing.
    let gaps = (0..20)
        .map(|_| in_a_shell("meets-waits", line))
        .find_map(|(said, gaps)| (said == "x\nx\n").then_some(gaps))
        .expect("the readers never came first, so this shows nothing");
    let late = gaps.iter().filter(|gap| gap.contains("took too long")).count();
    assert_eq!(late, 1, "{gaps:?}");
}

/// Only one thread of the recorder serves here. While it waits with a call of one unit that turns a link until a reader has gone by that
/// link, the unit that writes to the reader is served too: else none of the three would go on.
#[test]
fn a_call_that_waits_holds_up_no_other_unit() {
    let line = "mkdir one two; mkfifo one/p; ln -s one l; ln -s two m; \
        (test -e $INCREMENTAL_MARK/begin/a; cat l/p > said 2>&1 & sleep 0.5; mv -T m l; wait; test -e $INCREMENTAL_MARK/end/a) & \
        (test -e $INCREMENTAL_MARK/begin/b; sleep 1; echo x > one/p; test -e $INCREMENTAL_MARK/end/b) & wait";
    let mut read = 0;
    for _ in 0..20 {
        let (scratch, mark) = (Scratch::new("meets-aside"), Scratch::new("meets-aside-mark"));
        let settings = Settings {
            variables: vec!["PATH".to_owned()],
            mark: Some(mark.at.clone()),
            threads: 1,
            ..common::settings(&scratch.at)
        };
        let env = [("PATH", "/usr/bin:/bin".into()), (observer::MARK, mark.at.clone().into_os_string())];
        let env = env.map(|(name, value)| (name.to_owned(), value));
        let line = ["/bin/sh", "-c", line].map(Into::into);
        let mut watched = observer::start(&line, &scratch.at, &env, &settings, false).unwrap();
        assert_eq!(watched.wait().unwrap(), 0);
        // Where the machine is slow, the reader comes only after its link has turned, and finds nothing.
        if std::fs::read_to_string(scratch.at.join("said")).unwrap() == "x\n" {
            read += 1;
            let gaps = watched.seen("a", &[], &[]).gaps;
            assert!(!gaps.iter().any(|gap| gap.contains("took too long")), "{gaps:?}");
        }
        if read == 2 {
            return;
        }
    }
    assert!(read > 0, "the reader never came first, so this shows nothing");
}

/// To open a file can wait until another process gives up its hold on it. Where that one first gives the file another name, its call waits
/// for the open, and the open for it. The work goes on after a while, and the record names it.
#[test]
fn a_file_that_another_process_holds_is_a_gap_and_no_standstill() {
    let scratch = Scratch::in_memory("meets-lease");
    scratch.write("f", "x");
    let settings = Settings { variables: vec!["PATH".to_owned()], ..common::settings(&scratch.at) };
    let line = format!("{} leases f g", common::program(env!("CARGO_BIN_EXE_odd")));
    let began = std::time::Instant::now();
    let (ended, seen) = common::run(&scratch.at, &settings, &line);
    let took = began.elapsed().as_secs();
    assert_eq!(ended, 0);
    let ends_after = std::fs::read_to_string("/proc/sys/fs/lease-break-time").expect("when the kernel ends a lease");
    assert!(
        took < ends_after.trim().parse().expect("seconds"),
        "it took {took} s, until the kernel took the file away"
    );
    assert!(seen.gaps.iter().any(|gap| gap.contains("took too long")), "{:?}", seen.gaps);
}

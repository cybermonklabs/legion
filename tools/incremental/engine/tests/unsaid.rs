//! What a unit writes and does not say, while others were decided on what was there before.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside::tell_by;
use incremental::drive::{End, drive};
use incremental::message::{
    Answer, Asked, Complete, Ended, Given, Own, PutAnswer, Question, Ran, Seen, Unit, Used, Why,
};
use incremental::place::Below;
use incremental::world::World;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::sync::Mutex;
use std::thread::sleep;
use std::time::Duration;

fn later() {
    sleep(Duration::from_millis(70));
}

/// A run that asks this alone, and whose output is the answer that it gets.
fn asks(scratch: &Scratch, name: &str, question: &Question) -> Ran {
    let got = World::new(scratch.path("")).answer(question).unwrap();
    scratch.write(&format!("out/{name}"), &format!("{got:?}"));
    with_path(done(name, vec![Asked::Got(question.clone(), got)]), "text", &format!("out/{name}"))
}

/// How a run is made, with the look back or without.
type Run = fn(&Scratch, &mut Closures) -> BTreeMap<String, End>;

/// A run of a host that asks for the look back.
fn looks_back(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, End> {
    rounds(scratch, plugin).1
}

/// The same, with how often it decided all units once more.
fn rounds(scratch: &Scratch, plugin: &mut Closures) -> (usize, BTreeMap<String, End>) {
    let mut engine = scratch.engine(plugin);
    engine.look_back();
    let ends = drive(&mut engine, &[], 4).unwrap();
    (engine.looked_back(), ends)
}

/// What `reader` asks, by what kind of question it is.
fn questions() -> [(&'static str, Question); 6] {
    [
        ("a file", file("data/file")),
        ("a file that was not there", file("data/new")),
        ("the entries", Question::Dir("data".into())),
        ("the other entries", Question::OthersIn("data".into(), vec!["file".into()])),
        ("the tree", Question::Tree("data".into())),
        ("where a link leads", file("link")),
    ]
}

/// A project with what `reader` asks about, and the source of `writer`.
fn project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("data/file", "one");
    scratch.write("writer.src", "one");
    std::os::unix::fs::symlink("data/file", scratch.path("link")).unwrap();
    later();
    scratch
}

/// The runs of `reader`, and of `writer`, which waits for it: so `reader` is decided before, whatever the order of the rest.
/// `writer` renames files to where `reader` read once its source says "two", and says nothing of it, as compile-time code of a
/// language can. `is_hidden` gives the new file the time of the old one.
fn writes_unsaid(scratch: &Scratch, unit: &str, question: &Question, is_hidden: bool) -> Ran {
    if unit != "writer" {
        return asks(scratch, unit, question);
    }
    if scratch.read("writer.src") == "two" {
        renames(scratch, is_hidden);
    }
    asks(scratch, unit, &file("writer.src"))
}

fn renames(scratch: &Scratch, is_hidden: bool) {
    for name in ["file", "new"] {
        scratch.write("aside", "two");
        if is_hidden {
            let was = fs::metadata(scratch.path("data/file")).unwrap().modified().unwrap();
            fs::File::options().append(true).open(scratch.path("aside")).unwrap().set_modified(was).unwrap();
        }
        fs::rename(scratch.path("aside"), scratch.path("data").join(name)).unwrap();
    }
}

/// Whoever read there before was kept on what was there, and nothing showed it before the next run.
#[test]
fn whoever_read_what_a_later_unit_wrote_unsaid_is_decided_again_in_that_run() {
    for (name, question) in questions() {
        for (keeps_layers, is_hidden) in [(true, false), (true, true), (false, false), (false, true)] {
            let scratch = project();
            let run = |unit: &str| writes_unsaid(&scratch, unit, &question, is_hidden);
            let units = vec![unit("reader"), needs("writer", &["reader"])];
            let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
            looks_back(&scratch, &mut plugin);
            if keeps_layers {
                later();
                looks_back(&scratch, &mut plugin);
            }
            scratch.write("writer.src", "two");
            later();
            let ends = looks_back(&scratch, &mut plugin);
            let what = format!("{name}, layers {keeps_layers}, hidden {is_hidden}");
            assert!(matches!(ends["writer"], End::Ran(..)), "{what}: {ends:?}");
            let now = World::new(scratch.path("")).answer(&question).unwrap();
            assert_eq!(scratch.read("out/reader"), format!("{now:?}"), "{what}: {ends:?}");
            // So the next run finds nothing to do.
            let ends = looks_back(&scratch, &mut plugin);
            assert!(ends.values().all(|end| *end == KEPT), "{what}: {ends:?}");
        }
    }
}

/// What a unit says that it made or wrote is no reason for another round: the order of the units sees to that. Nor is what
/// came into a directory on the way, or what an output is that was put back, or what the plug-in moved aside as it heard that
/// the output comes back, where the run looked at what was there before.
#[test]
fn a_run_in_which_every_unit_says_what_it_wrote_decides_once() {
    let runs = |scratch: &Scratch, name: &str| {
        scratch.write(&format!("beside-{name}"), "");
        if name == "c" {
            return asks(scratch, name, &Question::Dir("said".into()));
        }
        let mut ran = asks(scratch, name, &file(&format!("{name}.src")));
        let path = format!("said/{}", scratch.read(&format!("{name}.src")));
        scratch.write(&path, "");
        ran.touched.push(Below { place: String::new(), path });
        ran
    };
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    let units = vec![unit("c"), unit("a"), needs("b", &["a"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| runs(&scratch, name));
    for (source, text) in [("a.src", "0"), ("a.src", "1"), ("b.src", "2"), ("a.src", "3")] {
        scratch.write(source, text);
        later();
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        assert_eq!(rounds, 0, "{source} {text}: {ends:?}");
    }
    fs::remove_file(scratch.path("out/a")).unwrap();
    let (count, ends) = rounds(&scratch, &mut plugin);
    assert!(count == 0 && matches!(ends["a"], End::Restored(_)), "{count}: {ends:?}");
    scratch.write("out/a", "somebody's");
    later();
    let aside = || fs::rename(scratch.path("out/a"), scratch.path("aside-a")).unwrap();
    plugin.comes_back = Some(("a".to_owned(), Box::new(aside)));
    let (count, ends) = rounds(&scratch, &mut plugin);
    assert!(count == 0 && matches!(ends["a"], End::Restored(_)), "{count}: {ends:?}");
    assert_eq!(scratch.read("aside-a"), "somebody's");
}

/// A project in which `maker` makes two files in one directory, and `reader` asks this about it, before `maker` or after it.
/// `writer` comes last, and does this as soon as its source says "two", and says nothing of it.
fn two_in_one_directory(
    scratch: &Scratch,
    question: &Question,
    reads_first: bool,
    unsaid: &dyn Fn(),
    mut then: impl FnMut(&mut Closures),
) {
    ["maker.src", "writer.src"].iter().for_each(|name| scratch.write(name, "one"));
    let run = |unit: &str| {
        if unit == "reader" {
            return asks(scratch, unit, question);
        }
        if unit == "writer" {
            if scratch.read("writer.src") == "two" {
                unsaid();
            }
            return asks(scratch, unit, &file("writer.src"));
        }
        let source = file("maker.src");
        let got = World::new(scratch.path("")).answer(&source).unwrap();
        ["made/deep/one", "made/deep/two"].into_iter().fold(done(unit, vec![Asked::Got(source, got)]), |ran, path| {
            scratch.write(path, path);
            with_path(ran, path, path)
        })
    };
    let units = if reads_first {
        vec![unit("reader"), needs("maker", &["reader"]), needs("writer", &["maker"])]
    } else {
        vec![unit("maker"), needs("reader", &["maker"]), needs("writer", &["reader"])]
    };
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    looks_back(scratch, &mut plugin);
    later();
    then(&mut plugin);
}

/// What `reader` asks about the directory in which the two files are, beside them.
fn beside_them() -> [(&'static str, Question); 3] {
    let two = vec!["one".into(), "two".into()];
    [
        ("a file", file("made/deep/mine")),
        ("the other entries", Question::OthersIn("made/deep".into(), two)),
        ("the entries", Question::Dir("made/deep".into())),
    ]
}

/// The engine looks at the way of each output as it puts it back. Where the directory was not there yet, or got another output
/// before, that look shows nobody else's write.
#[test]
fn what_the_run_itself_puts_back_is_no_news_to_it() {
    for (name, question) in beside_them() {
        for gone in ["made", "made/deep/one", "made/deep/two"] {
            for reads_first in [false, true] {
                // The list of all that is there changes by what comes back, and that is another matter.
                if reads_first && matches!(question, Question::Dir(_)) {
                    continue;
                }
                let scratch = Scratch::new();
                two_in_one_directory(&scratch, &question, reads_first, &|| (), |plugin| {
                    let gone_at = scratch.path(gone);
                    if gone == "made" {
                        fs::remove_dir_all(gone_at).unwrap()
                    } else {
                        fs::remove_file(gone_at).unwrap()
                    }
                    later();
                    let (count, ends) = rounds(&scratch, plugin);
                    let what = format!("{name}, {gone} gone, read first {reads_first}: {count} {ends:?}");
                    assert!(matches!(ends["maker"], End::Restored(_)) && ends["reader"] == KEPT, "{what}");
                    assert_eq!(count, 0, "{what}");
                });
            }
        }
    }
}

/// But what somebody else does there in that run is found, also where the run put outputs back at the same place: a file that
/// comes into the directory that the run made, and one that goes from a directory that was there.
#[test]
fn what_somebody_else_does_where_the_run_puts_something_back_is_found() {
    for (name, question) in beside_them() {
        for comes in [true, false] {
            for reads_first in [false, true] {
                let scratch = Scratch::new();
                let mine = scratch.path("made/deep/mine");
                if !comes {
                    scratch.write("made/deep/mine", "mine");
                }
                let unsaid = || if comes { fs::write(&mine, "mine").unwrap() } else { fs::remove_file(&mine).unwrap() };
                two_in_one_directory(&scratch, &question, reads_first, &unsaid, |plugin| {
                    if comes {
                        fs::remove_dir_all(scratch.path("made")).unwrap();
                    } else {
                        ["one", "two"]
                            .iter()
                            .for_each(|one| fs::remove_file(scratch.path("made/deep").join(one)).unwrap());
                    }
                    scratch.write("writer.src", "two");
                    later();
                    let (count, ends) = rounds(&scratch, plugin);
                    let what = format!("{name}, comes {comes}, read first {reads_first}: {count} {ends:?}");
                    assert!(matches!(ends["maker"], End::Restored(_)), "{what}");
                    let now = World::new(scratch.path("")).answer(&question).unwrap();
                    assert_eq!(scratch.read("out/reader"), format!("{now:?}"), "{what}");
                    assert!(count == 1 || reads_first && matches!(question, Question::Dir(_)), "{what}");
                });
            }
        }
    }
}

/// A host that does not ask for it gets one round, and the next run decides with nothing else changed: right one run late, and
/// never wrong for good. Also where the late write comes in the same tick of the clock as the look, leaves the size and sets
/// the time of the content back.
#[test]
fn a_host_that_does_not_ask_for_it_has_the_next_run_decide() {
    for (name, question) in questions() {
        for (keeps_layers, is_hidden) in [(true, false), (true, true), (false, false), (false, true)] {
            let scratch = project();
            let run = |unit: &str| writes_unsaid(&scratch, unit, &question, is_hidden);
            let units = vec![unit("reader"), needs("writer", &["reader"])];
            let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
            scratch.drive(&mut plugin);
            if keeps_layers {
                later();
                scratch.drive(&mut plugin);
            }
            scratch.write("writer.src", "two");
            let ends = scratch.drive(&mut plugin);
            let what = format!("{name}, layers {keeps_layers}, hidden {is_hidden}");
            assert_eq!(ends["reader"], KEPT, "{what}: {ends:?}");
            let ends = scratch.drive(&mut plugin);
            assert!(matches!(ends["reader"], End::Ran(..)) && ends["writer"] == KEPT, "{what}: {ends:?}");
            let now = World::new(scratch.path("")).answer(&question).unwrap();
            assert_eq!(scratch.read("out/reader"), format!("{now:?}"), "{what}");
        }
    }
}

/// A unit that says that it wrote into a directory does not hide what another one writes there later and does not say: a unit
/// between the two that lists the directory and was kept is decided once more. In the first run of all it ran, and does not start
/// a second time: the next run starts it.
#[test]
fn what_a_unit_says_does_not_hide_what_another_one_writes_there_after_it() {
    let scratch = Scratch::new();
    ["says.src", "writes.src"].iter().for_each(|name| scratch.write(name, "0"));
    let listing = Question::Dir("shared".into());
    let run = |name: &str| match name {
        "says" => {
            let mut ran = asks(&scratch, name, &file("says.src"));
            scratch.write("shared/said", &scratch.read("says.src"));
            ran.touched.push(Below { place: String::new(), path: "shared/said".into() });
            ran
        }
        "lists" => asks(&scratch, name, &listing),
        _ => {
            scratch.write("aside", "");
            let path = format!("shared/unsaid-{}", scratch.read("writes.src"));
            fs::rename(scratch.path("aside"), scratch.path(&path)).unwrap();
            asks(&scratch, name, &file("writes.src"))
        }
    };
    let units = vec![unit("says"), needs("lists", &["says"]), needs("writes", &["lists"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    for turn in 0..3 {
        ["says.src", "writes.src"].iter().for_each(|name| scratch.write(name, &turn.to_string()));
        later();
        let ends = looks_back(&scratch, &mut plugin);
        let now = format!("{:?}", World::new(scratch.path("")).answer(&listing).unwrap());
        assert_eq!(scratch.read("out/lists") == now, turn > 0, "turn {turn}: {ends:?}");
        if turn == 0 {
            let ends = looks_back(&scratch, &mut plugin);
            assert!(ran_for(&ends["lists"], &listing) && scratch.read("out/lists") == now, "{ends:?}");
        }
        let ends = looks_back(&scratch, &mut plugin);
        assert!(ends.values().all(|end| *end == KEPT), "turn {turn}: {ends:?}");
    }
}

/// Two units that each write what the other has read, and say so, get no round, and none of the two starts twice in one run:
/// each run ends with what is so after one start of each, and the next one goes on.
#[test]
fn two_units_that_say_that_they_write_what_the_other_read_start_once_in_each_run() {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    later();
    let count = Cell::new(0);
    let runs = |name: &str| {
        count.set(count.get() + 1);
        let (mine, other) = if name == "a" { ("a.src", "b.src") } else { ("b.src", "a.src") };
        let mut ran = asks(&scratch, name, &file(mine));
        scratch.write(other, &count.get().to_string());
        ran.touched.push(Below { place: String::new(), path: other.into() });
        ran
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), runs);
    for turn in 1..4 {
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        assert_eq!((rounds, count.get()), (0, 2 * turn), "{ends:?}");
    }
}

/// A unit that writes where it read before, and does not say so, does the same each time: another run in the first run of all
/// would be in vain.
#[test]
fn a_unit_that_writes_where_it_read_itself_runs_once_in_the_first_run() {
    let scratch = Scratch::new();
    scratch.write("shared/there", "");
    let count = Cell::new(0);
    let run = |name: &str| {
        count.set(count.get() + 1);
        let ran = asks(&scratch, name, &Question::Dir("shared".into()));
        scratch.write(&format!("shared/{}", count.get()), "");
        later();
        ran
    };
    let mut plugin = Closures::new(vec![unit("a")], |_, asked| yes(asked), run);
    looks_back(&scratch, &mut plugin);
    assert_eq!(count.get(), 1);
}

/// The output of a unit that was kept is no known write of the one that ran: who writes over it is found, and it comes back.
#[test]
fn an_output_that_another_unit_wrote_over_comes_back_in_that_run() {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    let run = |name: &str| {
        let ran = asks(&scratch, name, &file(&format!("{name}.src")));
        if name == "b" && scratch.read("b.src") == "1" {
            scratch.write("out/a", "over it");
        }
        ran
    };
    let units = vec![unit("a"), needs("b", &["a"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    looks_back(&scratch, &mut plugin);
    let made = scratch.read("out/a");
    scratch.write("b.src", "1");
    later();
    let ends = looks_back(&scratch, &mut plugin);
    assert_eq!(scratch.read("out/a"), made, "{ends:?}");
    let ends = looks_back(&scratch, &mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// Two units that each write what the other has read, and say nothing of it: each run ends, after one more round at most, and
/// the next one decides again.
#[test]
fn two_units_that_write_what_the_other_read_end_each_run() {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    later();
    let count = Cell::new(0);
    let run = |name: &str| {
        count.set(count.get() + 1);
        assert!(count.get() < 50, "the run does not end");
        let (mine, other) = if name == "a" { ("a.src", "b.src") } else { ("b.src", "a.src") };
        let ran = asks(&scratch, name, &file(mine));
        scratch.write(other, &count.get().to_string());
        ran
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    for turn in 0..4 {
        let before = count.get();
        let ends = looks_back(&scratch, &mut plugin);
        assert!(ends.values().all(End::is_good), "turn {turn}: {ends:?}");
        assert!((1..=4).contains(&(count.get() - before)), "turn {turn}: {} runs", count.get() - before);
    }
}

/// `a` was made from "0" and then from "1", and its source says "0" again, so that this run puts its older result back. `b` runs
/// beside it where `b_runs`, and does `beside` then, and `lists` asks for the entries of the directory with their outputs. Gives
/// how often all was decided once more, how each unit ended, and which ran.
fn puts_back(b_runs: bool, beside: impl Fn(&Scratch)) -> (Scratch, usize, BTreeMap<String, End>, Vec<String>) {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    let (ran, is_last) = (RefCell::new(Vec::new()), Cell::new(false));
    let runs = |name: &str| {
        ran.borrow_mut().push(name.to_owned());
        if name == "lists" {
            let got = World::new(scratch.path("")).answer(&Question::Dir("out".into())).unwrap();
            scratch.write("listed", &format!("{got:?}"));
            return with_path(done(name, vec![Asked::Got(Question::Dir("out".into()), got)]), "text", "listed");
        }
        let ran = asks(&scratch, name, &file(&format!("{name}.src")));
        if name == "b" && is_last.get() {
            later();
            beside(&scratch);
        }
        ran
    };
    let units = vec![unit("a"), unit("b"), needs("lists", &["a", "b"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
    for text in ["0", "1"] {
        scratch.write("a.src", text);
        later();
        looks_back(&scratch, &mut plugin);
    }
    scratch.write("a.src", "0");
    if b_runs {
        scratch.write("b.src", "1");
    }
    fs::remove_file(scratch.path("out/a")).unwrap();
    later();
    is_last.set(true);
    ran.take();
    let (rounds, ends) = rounds(&scratch, &mut plugin);
    drop(plugin);
    let ran = ran.take();
    (scratch, rounds, ends, ran)
}

/// What the engine itself puts back is no write of somebody else, whether a unit runs beside it or not: nothing is decided
/// again for it.
#[test]
fn an_output_that_the_engine_puts_back_starts_no_other_round() {
    for b_runs in [false, true] {
        let (_, rounds, ends, ran) = puts_back(b_runs, |_| ());
        assert!(matches!(ends["a"], End::Restored(_)) && ran.len() == usize::from(b_runs), "{ends:?} {ran:?}");
        assert_eq!(rounds, 0, "b runs: {b_runs}, {ends:?}");
    }
}

/// The engine knows what it left there, and not only where it wrote. Who writes over it after that is found, and it comes back.
/// Where the bytes are the same and only the time or a right is another one, nobody knows that before all is decided once more:
/// that is a round in which nothing runs. Whether a file is a program is part of what an output is, and other rights are not.
#[test]
fn who_writes_over_an_output_that_was_just_put_back_is_found_in_that_run() {
    let (scratch, ..) = puts_back(true, |_| ());
    let made = scratch.read("out/a");
    let set = |scratch: &Scratch, mode| {
        fs::set_permissions(scratch.path("out/a"), fs::Permissions::from_mode(mode)).unwrap();
    };
    let anew = |scratch: &Scratch, text: &str| {
        scratch.write("aside", text);
        fs::rename(scratch.path("aside"), scratch.path("out/a")).unwrap();
    };
    type Beside<'a> = &'a dyn Fn(&Scratch);
    let besides: [(&str, Beside); 4] = [
        ("other bytes", &|scratch| anew(scratch, "over it")),
        ("the same bytes", &|scratch| anew(scratch, &made)),
        ("another right", &|scratch| set(scratch, 0o640)),
        ("a program", &|scratch| set(scratch, 0o755)),
    ];
    for (name, beside) in besides {
        let is_first = Cell::new(true);
        let (scratch, rounds, ends, ran) = puts_back(true, |scratch| {
            if is_first.replace(false) {
                beside(scratch);
            }
        });
        assert_eq!((rounds, &ran[..]), (1, &["b".to_owned()][..]), "{name}: {ends:?}");
        assert_eq!(scratch.read("out/a"), made, "{name}: {ends:?}");
        let mode = fs::metadata(scratch.path("out/a")).unwrap().permissions().mode();
        assert_eq!(mode & 0o111, 0, "{name}: {ends:?}");
    }
}

/// `a` and `b` each have a file in `made/of`, which is gone and comes back. `first` is done as the outputs of a unit are about to
/// come back. Gives how often all was decided once more, and how each unit ended.
fn come_back(first: &dyn Fn(&Scratch, &str)) -> (Scratch, usize, BTreeMap<String, End>) {
    let scratch = Scratch::new();
    ["a.src", "b.src"].iter().for_each(|name| scratch.write(name, "0"));
    let run = |name: &str| {
        let ran = asks(&scratch, name, &file(&format!("{name}.src")));
        scratch.write(&format!("made/of/{name}"), "made");
        with_path(ran, "made", &format!("made/of/{name}"))
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
    looks_back(&scratch, &mut plugin);
    later();
    looks_back(&scratch, &mut plugin);
    fs::remove_dir_all(scratch.path("made")).unwrap();
    later();
    plugin.before_put = Some(Box::new(|name, puts| {
        first(&scratch, name);
        vec![PutAnswer::Put; puts.len()]
    }));
    let (rounds, ends) = rounds(&scratch, &mut plugin);
    drop(plugin);
    (scratch, rounds, ends)
}

/// Who writes into an output right after it came back is found by the time of its content, also in the same tick of the clock and
/// with as many bytes: the unit runs, or all is decided once more. Nothing that was put back has to be read again, in this run or
/// in the next one.
#[test]
fn who_writes_into_an_output_right_after_it_came_back_is_found() {
    for turn in 0..20 {
        let (scratch, rounds, ends) = come_back(&|scratch, name| {
            if name == "b" {
                fs::write(scratch.path("made/of/a"), "over").unwrap();
            }
        });
        assert!(rounds > 0 || matches!(ends["a"], End::Ran(..)), "{turn}: {ends:?}");
        assert_eq!(scratch.read("made/of/a"), "made", "{turn}: {ends:?}");
    }
    let (scratch, rounds, ends) = come_back(&|_, _| ());
    assert!(["a", "b"].iter().all(|name| matches!(ends[*name], End::Restored(_))), "{ends:?}");
    assert_eq!(rounds, 0, "{ends:?}");
    let stamps = scratch.store().stamps().unwrap();
    for name in ["a", "b"] {
        let path = scratch.path(&format!("made/of/{name}"));
        let (known, there) = (stamps.files.get(&path).expect("what came back is known"), fs::metadata(&path).unwrap());
        assert_eq!(
            (known.stamp.file.1, known.stamp.changed),
            (there.ino(), (there.ctime(), there.ctime_nsec())),
            "{name}"
        );
        assert!(known.content.is_some(), "{name}");
    }
}

/// The same by the looks alone, for each kind of question, for a file and for a directory whose place the engine writes: what
/// somebody else writes there before counts, and after it, and what the engine writes does not.
#[test]
fn what_the_engine_writes_is_known_by_what_it_left_there() {
    let out = || "out".to_owned();
    let asks = [
        file("out/a"),
        Question::Link("out/a".into()),
        Question::Dir(out()),
        Question::DirWithout(out(), vec!["b".into()]),
        Question::OthersIn(out(), vec!["b".into()]),
        Question::Tree(out()),
        Question::File("out/dir/in".into()),
        Question::Dir("out/dir".into()),
        Question::Tree("out/dir".into()),
    ];
    for question in asks {
        let is_of_dir = format!("{question:?}").contains("out/dir");
        let is_of_file = matches!(&question, Question::File(_) | Question::Link(_));
        // Of a path that is no directory only what is there counts, and of a directory which entries it has.
        let place = if is_of_dir { "out/dir" } else { "out/a" };
        for when in ["nobody", "before", "after"] {
            let scratch = Scratch::new();
            ["out/a", "out/b", "out/dir/in"].iter().for_each(|path| scratch.write(path, "one"));
            let world = World::new(scratch.path(""));
            world.keep_all();
            world.answer(&question);
            let somebody_else = || {
                later();
                scratch.write("aside", "somebody else's");
                let to = match (is_of_file, is_of_dir) {
                    (true, false) => "out/a",
                    (true, true) => "out/dir/in",
                    (false, false) => "out/more",
                    (false, true) => "out/dir/more",
                };
                fs::rename(scratch.path("aside"), scratch.path(to)).unwrap();
                later();
            };
            if when == "before" {
                somebody_else();
            }
            let write = world.begins_to_write(vec![scratch.path(place)]);
            if is_of_dir {
                fs::remove_dir_all(scratch.path(place)).unwrap();
                scratch.write("out/dir/in", "two");
                scratch.write("out/dir/new", "two");
            } else {
                fs::remove_file(scratch.path(place)).unwrap();
                scratch.write(place, "two");
            }
            world.wrote(write);
            if when == "after" {
                somebody_else();
            }
            let found = world.found_another(|_, _| false);
            assert_eq!(found.is_some(), when != "nobody", "{question:?}, {when}: {found:?}");
        }
    }
}

/// Of a path that can't be looked at nobody knows whether it is another one than the one that a unit did not find there.
/// The next run decides by the same record.
#[test]
fn a_path_that_can_not_be_looked_at_starts_no_other_round() {
    let scratch = Scratch::new();
    scratch.write("shut/in", "");
    fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(0o000)).unwrap();
    let question = file("shut/none");
    let can_look = World::new(scratch.path("")).answer(&question) == Some(Answer::Absent);
    let runs = |name: &str| {
        scratch.write("out/a", "");
        with_path(done(name, vec![Asked::Got(question.clone(), Answer::Absent)]), "text", "out/a")
    };
    let mut plugin = Closures::new(vec![unit("a")], |_, asked| yes(asked), runs);
    let (first, second) = (rounds(&scratch, &mut plugin), rounds(&scratch, &mut plugin));
    fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(0o755)).unwrap();
    assert_eq!((first.0, second.0), (0, 0), "{first:?} {second:?}");
    // Root can look there.
    assert_eq!(matches!(second.1["a"], End::Ran(..)), !can_look, "{second:?}");
}

/// Nor does a run say that something changed there, whether it decides once or twice, also where somebody took the right to look only
/// after the unit had run. Nor does it of a file that is there, where the unit says "nothing" because it could not open it the way it
/// wanted.
#[test]
fn of_what_a_unit_could_not_open_no_run_says_that_it_changed() {
    const NAME: &str = "looks where it may not";
    said_of(NAME);
    let scratch = Scratch::new();
    ["shut/in", "soon/in", "data/there", "data/kept", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
    let shuts = |name: &str, mode| fs::set_permissions(scratch.path(name), fs::Permissions::from_mode(mode)).unwrap();
    shuts("shut", 0o000);
    let runs = |name: &str| match name {
        "kept" => asks(&scratch, name, &file("data/kept")),
        "writer" => {
            later();
            shuts("soon", 0o755);
            shuts("soon", 0o000);
            scratch.write("aside", &scratch.read("each.src"));
            fs::rename(scratch.path("aside"), scratch.path("data/kept")).unwrap();
            asks(&scratch, name, &file("each.src"))
        }
        _ => {
            let mut ran = asks(&scratch, name, &file("each.src"));
            let nothing = |path| Asked::Got(file(path), Answer::Absent);
            ran.asked.extend(["shut/none", "soon/none", "data/there"].map(nothing));
            ran
        }
    };
    let mut plugin =
        Closures::new(vec![unit(NAME), unit("kept"), needs("writer", &[NAME, "kept"])], |_, asked| yes(asked), runs);
    let mut all = Vec::new();
    for turn in ["0", "0", "1", "2"] {
        scratch.write("each.src", turn);
        later();
        all.push((rounds(&scratch, &mut plugin).0, said_of(NAME)));
    }
    ["shut", "soon"].iter().for_each(|name| shuts(name, 0o755));
    assert_eq!(all, [(0, vec![]), (0, vec![]), (1, vec![]), (1, vec![])]);
}

/// A unit that moves a file, once: a second start does not find it any more.
fn moves(scratch: &Scratch, name: &str) -> Ran {
    let moved = fs::rename(scratch.path(&format!("{name}/old")), scratch.path(&format!("{name}/new")));
    match moved {
        Ok(()) => done(name, Vec::new()),
        Err(error) => Ran { ended: Ended::Failed, word: Some(error.to_string()), ..done(name, Vec::new()) },
    }
}

/// `gives` puts a file, unsaid, where `lists` and `beside` listed before. `lists` was kept, so it starts in that run, for the first
/// time. Each of the others had run in it, and none starts a second time: not where a directory that it read is another one now,
/// not where its record may miss something, not where nobody saw what it read, not where it failed, and not where it changed
/// itself what it had read. So no unit meets what it left in the same run, as in a build that starts each unit once. The next
/// run starts each of them.
#[test]
fn a_round_starts_only_who_did_not_run() {
    let scratch = Scratch::new();
    let ran = RefCell::new(Vec::new());
    let shared = || Question::Dir("shared".into());
    let now = || format!("{:?}", World::new(scratch.path("")).answer(&shared()).unwrap());
    let runs = |name: &str| {
        ran.borrow_mut().push(name.to_owned());
        let count = ran.borrow().iter().filter(|one| *one == name).count();
        match name {
            "lists" => asks(&scratch, name, &shared()),
            "beside" => {
                let mut ran = asks(&scratch, name, &shared());
                ran.asked.extend(asks(&scratch, "aside", &file("each.src")).asked);
                ran
            }
            "gives" => {
                let gives = scratch.read("gives.src");
                if !gives.is_empty() {
                    later();
                    fs::rename(scratch.path("out/aside"), scratch.path("shared").join(gives)).unwrap();
                }
                asks(&scratch, name, &file("gives.src"))
            }
            "moves" | "partly" => Ran { complete: Complete::No("it moves a file".into()), ..moves(&scratch, name) },
            "unseen" => Ran { observed_by: None, ..moves(&scratch, name) },
            "itself" => {
                let there = file("itself/new");
                let was = World::new(scratch.path("")).answer(&there).unwrap();
                Ran { asked: vec![Asked::Got(there, was)], ..moves(&scratch, name) }
            }
            _ => {
                let word = Some(format!("start {count}"));
                Ran { ended: Ended::Failed, word, ..done(name, Vec::new()) }
            }
        }
    };
    let each = ["moves", "partly", "unseen", "itself", "fails", "beside", "gives"];
    let list = vec![Seen::Got(own("list", "m"), Answer::Found("1".to_owned()))];
    let units = vec![
        unit("moves"),
        // Nobody says what of this list a run used whose record may miss something.
        Unit { sees: Some(list), ..unit("partly") },
        unit("unseen"),
        unit("itself"),
        unit("fails"),
        unit("beside"),
        unit("lists"),
        needs("gives", &["lists", "beside"]),
    ];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
    let count = Cell::new(0);
    let mut run = |gives: &str, each_src: &str| {
        scratch.write("gives.src", gives);
        scratch.write("each.src", each_src);
        count.set(count.get() + 1);
        for name in ["moves", "partly", "unseen", "itself"] {
            scratch.write(&format!("{name}/old"), &count.get().to_string());
        }
        later();
        let ends = looks_back(&scratch, &mut plugin);
        (ends, ran.take())
    };
    scratch.write("shared/0", "");
    run("", "first");
    for turn in 1..4 {
        let before = now();
        let (ends, ran) = run(&turn.to_string(), &format!("{turn}"));
        let times = |name: &str| ran.iter().filter(|one| *one == name).count();
        let what = format!("turn {turn}: {ran:?} {ends:?}");
        assert_eq!((each.map(times), times("lists")), ([1; 7], 1), "{what}");
        assert!(each[..4].iter().all(|name| matches!(ends[*name], End::Ran(..))), "{what}");
        assert!(matches!(&ends["fails"], End::Failed(_, word) if word == "start 1"), "{what}");
        assert_eq!((scratch.read("out/lists"), scratch.read("out/beside")), (now(), before), "{what}");
        // With nothing given, and nothing changed that `beside` read but the directory.
        let (ends, ran) = run("", &format!("{turn}"));
        assert!(ran_for(&ends["beside"], &shared()) && ends["lists"] == KEPT, "turn {turn}: {ran:?} {ends:?}");
        assert_eq!(scratch.read("out/beside"), now(), "turn {turn}");
    }
}

/// What changes after a unit read it and before the unit ends: the record may not have the state of after beside a result of
/// before. So the next run starts the unit, whether it says what it got or leaves that to the engine, and the one after keeps it.
#[test]
fn what_changes_between_the_read_and_the_end_of_a_unit_has_the_next_run_start_it() {
    let changes =
        [("a file", file("data/file")), ("the entries", Question::Dir("data".into())), ("not there", file("data/new"))];
    for (name, question) in changes {
        for (says, is_hidden) in [(false, false), (true, false), (false, true), (true, true)] {
            for run in [looks_back as Run, |scratch, plugin| scratch.drive(plugin)] {
                let scratch = project();
                let now = || format!("{:?}", World::new(scratch.path("")).answer(&question).unwrap());
                let (before, is_first) = (now(), Cell::new(true));
                let runs = |unit: &str| {
                    let mut ran = asks(&scratch, unit, &question);
                    if !says {
                        ran.asked = vec![Asked::Alone(question.clone())];
                    }
                    if is_first.replace(false) {
                        renames(&scratch, is_hidden);
                    }
                    ran
                };
                let mut plugin = Closures::new(vec![unit("reader")], |_, asked| yes(asked), runs);
                let what = format!("{name}, says {says}, hidden {is_hidden}");
                for is_right in [false, true] {
                    let ends = run(&scratch, &mut plugin);
                    assert!(matches!(ends["reader"], End::Ran(..)), "{what}: {ends:?}");
                    let made = scratch.read("out/reader");
                    assert_eq!(made, if is_right { now() } else { before.clone() }, "{what}: {ends:?}");
                }
                let ends = run(&scratch, &mut plugin);
                assert_eq!(ends["reader"], KEPT, "{what}");
            }
        }
    }
}

/// A unit that reads what another one makes and does not name it starts again in the first run, as the parts would not fit each
/// other else. The second time it can rest on what it wrote the first time. Where that is no output, its result is not kept: the
/// next run starts it, once, and that result is. Where the second start fails, the words say that it was one.
#[test]
fn what_starts_twice_in_one_run_and_meets_what_it_wrote_is_not_kept() {
    for (fails, run) in
        [(false, looks_back as Run), (true, looks_back), (false, |scratch, plugin| scratch.drive(plugin))]
    {
        let scratch = Scratch::new();
        let ran = RefCell::new(Vec::new());
        let runs = |name: &str| {
            ran.borrow_mut().push(name.to_owned());
            if name == "gives" {
                later();
                return asks(&scratch, name, &file("gives.src"));
            }
            let mut one = asks(&scratch, name, &file("out/gives"));
            if fails && scratch.path("log").exists() {
                (one.ended, one.word) = (Ended::Failed, Some("the log is there".into()));
            }
            scratch.write("log", "");
            one.touched.push(Below { place: String::new(), path: "log".into() });
            one
        };
        scratch.write("gives.src", "");
        later();
        let mut plugin = Closures::new(vec![unit("both"), unit("gives")], |_, asked| yes(asked), runs);
        let ends = run(&scratch, &mut plugin);
        assert_eq!(ran.take(), ["both", "gives", "both"], "{ends:?}");
        if fails {
            let says = "the log is there; it had run in this run already, and this was its second start";
            assert!(matches!(&ends["both"], End::Failed(_, word) if word == says), "{ends:?}");
            continue;
        }
        let ends = run(&scratch, &mut plugin);
        assert_eq!(ran.take(), ["both"], "{ends:?}");
        assert!(ran_without(&ends["both"], "incomplete/ran_twice", "it ran twice in this run"), "{ends:?}");
        let ends = run(&scratch, &mut plugin);
        assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// Two units that read what the other makes start each other, and each starts twice at most in one run, also where there is a
/// round for a good reason. The run ends as it is, and the next one goes on: neither is given out as if it fitted.
#[test]
fn two_units_that_read_what_the_other_makes_start_twice_at_most() {
    let scratch = Scratch::new();
    let ran = RefCell::new(Vec::new());
    let starts = Cell::new(0);
    let runs = |name: &str| {
        ran.borrow_mut().push(name.to_owned());
        starts.set(starts.get() + 1);
        assert!(starts.get() < 100, "the run does not end");
        let other = match name {
            "a" => "out/b",
            "b" => "out/a",
            "lists" => return asks(&scratch, name, &Question::Dir("shared".into())),
            _ => {
                later();
                scratch.write(&format!("shared/{}", starts.get()), "");
                return asks(&scratch, name, &file("gives.src"));
            }
        };
        let ran = asks(&scratch, name, &file(other));
        scratch.write(&format!("out/{name}"), &starts.get().to_string());
        ran
    };
    let units = vec![unit("a"), unit("b"), unit("lists"), needs("gives", &["a", "b", "lists"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
    scratch.write("shared/0", "");
    for turn in 0..4 {
        scratch.write("gives.src", &turn.to_string());
        later();
        let ends = looks_back(&scratch, &mut plugin);
        let ran = ran.take();
        let times = ["a", "b"].map(|name| ran.iter().filter(|one| *one == name).count());
        assert!(times.iter().all(|times| *times <= 2) && times != [0, 0], "turn {turn}: {ran:?} {ends:?}");
        assert!(ends.values().all(End::is_good), "turn {turn}: {ends:?}");
    }
}

/// How `reader` can rest on what `low` makes, by what it asks. An answer of the plug-in is its own, or rests on another one of its.
/// `in part` is a unit that sees the output and says which name of it it used.
const RESTS: [&str; 9] = [
    "the output",
    "the file",
    "a link to it",
    "its tree",
    "an answer",
    "an answer on an answer",
    "an answer on a list",
    "an answer on the output",
    "in part",
];

fn of_low(how: &str) -> Question {
    match how {
        "the output" | "in part" => Question::Output("low".into(), "text".into()),
        "the file" => file("made/low"),
        "a link to it" => file("link"),
        "its tree" => Question::Tree("made".into()),
        "an answer" => own("of", "low"),
        "an answer on an answer" => own("over", "low"),
        "an answer on a list" => own("in list", "low"),
        "an answer on the output" => own("on output", "low"),
        _ => unreachable!("{how}"),
    }
}

/// The second round makes `low` anew, by a run or out of the store. Whatever answer of the first round rests on what it made then
/// is another one, for a unit that was kept there and for one that ran there. Each reader is decided before `writer` changes what
/// `low` read, and nobody says so.
#[test]
fn whatever_rests_on_what_a_unit_made_is_asked_again_once_the_second_round_made_that_anew() {
    for (how, reads_itself) in RESTS.into_iter().flat_map(|how| [(how, false), (how, true)]) {
        let scratch = Scratch::new();
        ["data/file", "writer.src"].iter().for_each(|name| scratch.write(name, "one"));
        scratch.write("reader.src", "0");
        std::os::unix::fs::symlink("made/low", scratch.path("link")).unwrap();
        fs::create_dir_all(scratch.path("made")).unwrap();
        later();
        let list = |name: &str, of| (name.to_owned(), vec![Seen::Asked(of)]);
        let views = [list("low", of_low("in part")), list("over low", Question::View("low".into()))].into();
        let sees = (how == "in part").then(|| vec![Seen::Asked(Question::View("low".into()))]);
        let reader = Unit { sees, ..needs("reader", &["low"]) };
        let units = vec![Unit { views, ..unit("low") }, reader, needs("writer", &["reader"])];
        let low = || fs::read_to_string(scratch.path("made/low")).unwrap_or_default();
        let answer = |_: Option<&str>, asked: &Question| -> Given {
            match asked {
                Question::Own(kind, _) if kind == "of" => layer(&low(), &[file("made/low")]),
                Question::Own(kind, _) if kind == "over" => layer(&low(), &[own("of", "low")]),
                Question::Own(kind, _) if kind == "in list" => layer(&low(), &[Question::View("over low".into())]),
                Question::Own(kind, _) if kind == "on output" => {
                    layer(&low(), &[Question::Output("low".into(), "text".into())])
                }
                _ => yes(asked),
            }
        };
        let run = |name: &str| match name {
            "low" => {
                let read = scratch.read("data/file");
                let ran = asks(&scratch, name, &file("data/file"));
                scratch.write("made/low", &read);
                with_path(ran, "text", "made/low")
            }
            "reader" => {
                scratch.write("out/reader", &format!("{} of {}", low(), scratch.read("reader.src")));
                let mut ran = done(name, vec![Asked::Alone(file("reader.src"))]);
                if how == "in part" {
                    ran.used = Some(Used { keys: vec![(vec![1], vec![7])], list: false });
                } else if how.starts_with("an answer") {
                    ran.asked.push(got(of_low(how), &low()));
                } else {
                    ran.asked.push(Asked::Alone(of_low(how)));
                }
                with_path(ran, "text", "out/reader")
            }
            _ => {
                let source = scratch.read("writer.src");
                let text = source.split(' ').next().unwrap();
                if scratch.read("data/file") != text {
                    scratch.write("aside", text);
                    fs::rename(scratch.path("aside"), scratch.path("data/file")).unwrap();
                }
                asks(&scratch, name, &file("writer.src"))
            }
        };
        let mut plugin = Closures::new(units, answer, run);
        plugin.differs = Box::new(|_| Some(vec![(vec![1], vec![7])]));
        looks_back(&scratch, &mut plugin);
        looks_back(&scratch, &mut plugin);
        // the third one is what `low` made before
        for (turn, text) in ["two", "three", "two"].into_iter().enumerate() {
            // another source each time, so that `writer` runs
            scratch.write("writer.src", &format!("{text} {turn}"));
            if reads_itself {
                scratch.write("reader.src", &(turn + 1).to_string());
            }
            later();
            let ends = looks_back(&scratch, &mut plugin);
            let what = format!("{how}, it has an edit itself: {reads_itself}, turn {turn}: {ends:?}");
            assert_eq!(scratch.read("made/low"), text, "{what}");
            assert_eq!(scratch.read("out/reader"), format!("{text} of {}", scratch.read("reader.src")), "{what}");
            let ends = looks_back(&scratch, &mut plugin);
            assert!(ends.values().all(|end| *end == KEPT), "{what}, and then {ends:?}");
        }
    }
}

/// `itself` ran in the first round and left something else than what it had read there: its own output, or a file of which it says
/// that it wrote it and that is the output of `late` too. A second start would meet that alone, so there is none in the second
/// round, which starts `kept`. A directory that it made is not all that is in it: what `late` makes there is what `late` makes.
#[test]
fn what_a_unit_left_itself_does_not_start_it_again() {
    let asks_of: [(&str, Question, bool); 6] = [
        ("its output", file("out/itself"), true),
        ("an answer on its file", own("on file", "out/itself"), true),
        ("an answer on its output", own("on output", "itself"), true),
        ("what both write", file("both/late"), true),
        ("an answer on what both write", own("on file", "both/late"), true),
        ("what another one makes in its directory", file("both/late"), false),
    ];
    for (what, question, writes) in asks_of {
        let scratch = Scratch::new();
        ["data/file", "each.src", "both/late"].iter().for_each(|name| scratch.write(name, "0"));
        let read = |path: &str| fs::read_to_string(scratch.path(path)).unwrap_or_default();
        let answer = |_: Option<&str>, asked: &Question| -> Given {
            match asked {
                Question::Own(kind, path) if kind == "on file" => layer(&read(path), &[file(path)]),
                Question::Own(kind, unit) if kind == "on output" => {
                    layer(&read("out/itself"), &[Question::Output(unit.clone(), "text".into())])
                }
                _ => yes(asked),
            }
        };
        let ran = RefCell::new(Vec::new());
        let runs = |name: &str| {
            ran.borrow_mut().push(name.to_owned());
            let turn = scratch.read("each.src");
            match name {
                "kept" => asks(&scratch, name, &file("data/file")),
                "itself" => {
                    let was = match &question {
                        Question::Own(_, of) if of == "both/late" => Answer::Found(read("both/late")),
                        Question::Own(..) => Answer::Found(read("out/itself")),
                        _ => World::new(scratch.path("")).answer(&question).unwrap(),
                    };
                    let mut ran = asks(&scratch, name, &file("each.src"));
                    ran.asked.push(Asked::Got(question.clone(), was));
                    scratch.write("out/itself", &format!("{turn} of itself"));
                    let path = if writes { "both/late" } else { "both" };
                    if path == "both/late" {
                        scratch.write(path, &format!("{turn} of itself"));
                    }
                    ran.touched.push(Below { place: String::new(), path: path.into() });
                    ran
                }
                "late" => {
                    scratch.write("both/late", &format!("{turn} of late"));
                    with_path(done(name, vec![Asked::Alone(file("each.src"))]), "text", "both/late")
                }
                _ => {
                    later();
                    scratch.write("aside", &turn);
                    fs::rename(scratch.path("aside"), scratch.path("data/file")).unwrap();
                    asks(&scratch, name, &file("each.src"))
                }
            }
        };
        let units = vec![unit("kept"), unit("itself"), needs("late", &["itself"]), needs("writer", &["kept", "late"])];
        let mut plugin = Closures::new(units, answer, runs);
        looks_back(&scratch, &mut plugin);
        for turn in 1..4 {
            scratch.write("each.src", &turn.to_string());
            later();
            ran.take();
            let (rounds, ends) = rounds(&scratch, &mut plugin);
            let ran = ran.take();
            let times = ["kept", "itself"].map(|name| ran.iter().filter(|one| *one == name).count());
            assert_eq!((rounds, times), (1, [1, if writes { 1 } else { 2 }]), "{what}, turn {turn}: {ran:?} {ends:?}");
        }
    }
}

/// What the engine said in this program, which other tests of it can have at the same time.
static SAID: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// Takes what the engine said of this unit, whose name no other test has.
fn said_of(unit: &str) -> Vec<String> {
    tell_by(|text| SAID.lock().unwrap().push(text.to_owned()));
    let begin = format!("{unit}: ");
    SAID.lock().unwrap().extract_if(.., |line| line.starts_with(&begin)).collect()
}

/// `asks` ran in the first round, and the plug-in answers its question another way after that. No path is named in it, no time says
/// it, and it rests on no output, so `asks` does not start again in that run. The run says so, and the next one starts it. Where the
/// answer stays, nobody says anything.
#[test]
fn an_answer_that_is_another_one_after_a_unit_ran_is_said() {
    said_of("asks the plug-in");
    let scratch = Scratch::new();
    ["data/file", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
    let (may, starts) = (Cell::new("yes"), Cell::new(0));
    let next = Cell::new("yes");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => Given::Answer(Answer::Found(may.get().to_owned())),
        _ => yes(asked),
    };
    let runs = |name: &str| match name {
        "kept" => asks(&scratch, name, &file("data/file")),
        "asks the plug-in" => {
            starts.set(starts.get() + 1);
            let mut ran = asks(&scratch, name, &file("each.src"));
            ran.asked.push(got(own("may write", "it"), may.get()));
            ran
        }
        _ => {
            later();
            scratch.write("aside", &scratch.read("each.src"));
            fs::rename(scratch.path("aside"), scratch.path("data/file")).unwrap();
            may.set(next.get());
            asks(&scratch, name, &file("each.src"))
        }
    };
    let units = vec![unit("kept"), unit("asks the plug-in"), needs("writer", &["kept", "asks the plug-in"])];
    let mut plugin = Closures::new(units, answer, runs);
    looks_back(&scratch, &mut plugin);
    for (turn, then) in ["yes", "no", "no", "yes"].into_iter().enumerate() {
        let was = may.get();
        next.set(then);
        scratch.write("each.src", &(turn + 1).to_string());
        later();
        let before = starts.get();
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        assert_eq!((rounds, starts.get()), (1, before + 1), "turn {turn}: {ends:?}");
        let said = said_of("asks the plug-in");
        let is_one = said.len() == 1 && said[0].contains(r#"{"own":["may write","it"]} changed after it had run"#);
        assert!(if was == then { said.is_empty() } else { is_one }, "turn {turn}: {said:?}");
        looks_back(&scratch, &mut plugin);
        assert_eq!(starts.get(), before + 1 + i32::from(was != then), "turn {turn}");
    }
}

/// `writer` writes a file unsaid that `middle` had read, and `middle`, which starts in the second round, then writes one unsaid that
/// `read before` had read. There is no third round. The run says that `read before` waits for the next one, and that starts it. Where
/// `middle` writes what is there already, all is as it should be, and nobody says anything.
#[test]
fn what_changes_again_after_the_second_round_is_said() {
    said_of("read before");
    let scratch = Scratch::new();
    ["data/one", "data/two", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
    let puts = |path: &str, text: &str| {
        later();
        scratch.write("aside", text);
        fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
    };
    let runs = |name: &str| match name {
        "read before" => asks(&scratch, name, &file("data/two")),
        "middle" => {
            let ran = asks(&scratch, name, &file("data/one"));
            puts("data/two", scratch.read("data/one").split(' ').next().unwrap());
            ran
        }
        _ => {
            puts("data/one", &scratch.read("each.src"));
            asks(&scratch, name, &file("each.src"))
        }
    };
    let units = vec![unit("read before"), needs("middle", &["read before"]), needs("writer", &["middle"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
    (0..2).for_each(|_| drop(looks_back(&scratch, &mut plugin)));
    said_of("read before");
    for (turn, (text, is_left)) in [("1 a", true), ("1 b", false), ("2 a", true)].into_iter().enumerate() {
        scratch.write("each.src", text);
        later();
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        assert!(rounds == 1 && ends["read before"] == KEPT, "turn {turn}: {rounds} {ends:?}");
        let said = said_of("read before");
        let is_one = said.len() == 1 && said[0].contains("data/two changed after all had been decided once more");
        assert!(if is_left { is_one } else { said.is_empty() }, "turn {turn}: {said:?}");
        let ends = looks_back(&scratch, &mut plugin);
        assert_eq!(ran_for(&ends["read before"], &file("data/two")), is_left, "turn {turn}: {ends:?}");
    }
}

/// Something that a unit read changes while it still runs, so nobody knows which it saw, or its record says what was there before.
/// It starts no second time for that, and the run says once that the next one starts it, which then has no more to say. Where the
/// unit says that it wrote or changed that itself, or that it may have written anywhere, nobody says anything.
#[test]
fn what_changes_while_a_unit_runs_is_said_where_the_unit_did_not_do_it() {
    const NAME: &str = "runs meanwhile";
    said_of(NAME);
    let reads =
        [("data/file", file("data/file")), ("data", Question::Dir("data".into())), ("data/new", file("data/new"))];
    for (path, question) in reads {
        let all = [
            "nobody's",
            "another one's",
            "another one's, by the paths",
            "its own",
            "its own, by the paths",
            "its own, perhaps",
        ];
        for whose in all {
            for is_alone in [false, true] {
                let what = format!("{path}, {whose}, alone {is_alone}");
                let (scratch, is_first) = (project(), Cell::new(whose != "nobody's"));
                let runs = |name: &str| {
                    let mut ran = asks(&scratch, name, &question);
                    if is_alone {
                        ran.asked = vec![Asked::Alone(question.clone())];
                    }
                    if is_first.replace(false) {
                        later();
                        renames(&scratch, false);
                        later();
                    }
                    if whose == "its own" {
                        let of = |path: &str| Below { place: String::new(), path: path.into() };
                        ran.touched = vec![of("data/file"), of("data/new")];
                    }
                    let changed = match whose {
                        "its own, perhaps" => vec!["/".to_owned()],
                        "its own, by the paths" => vec!["data/file".to_owned(), "data/new".to_owned()],
                        // A directory that a unit only made stays its own, and what others put there is theirs.
                        "another one's, by the paths" if path != "data" => {
                            vec!["else/new".to_owned(), "data/".to_owned()]
                        }
                        "another one's, by the paths" => vec!["else".to_owned()],
                        _ => Vec::new(),
                    };
                    ran.own = Some(Box::new(Own { changed, ..Own::default() }));
                    ran
                };
                let mut plugin = Closures::new(vec![unit(NAME)], |_, asked| yes(asked), runs);
                let (rounds, ends) = rounds(&scratch, &mut plugin);
                assert!(rounds == 0 && matches!(ends[NAME], End::Ran(..)), "{what}: {rounds} {ends:?}");
                let said = said_of(NAME);
                let line = format!("{NAME}: {path} changed while it ran: the next run starts it");
                let wanted = if whose.starts_with("another one's") { vec![line] } else { Vec::new() };
                assert_eq!(said, wanted, "{what}");
                let ends = looks_back(&scratch, &mut plugin);
                assert_eq!(matches!(ends[NAME], End::Ran(..)), whose != "nobody's", "{what}: {ends:?}");
                assert_eq!((looks_back(&scratch, &mut plugin)[NAME].clone(), said_of(NAME)), (KEPT, vec![]), "{what}");
            }
        }
    }
}

/// The same in a run that decides all once more. A unit that starts again there, as `low` gives it something else, has seen all as it
/// is now, and nothing is said. One that does not start again is said once.
#[test]
fn what_changed_while_a_unit_ran_is_not_said_where_it_starts_again_in_that_run() {
    const NAME: &str = "runs in both rounds";
    said_of(NAME);
    for is_again in [true, false] {
        let (scratch, starts) = (Scratch::new(), Cell::new(0));
        ["data/low", "data/kept", "data/meanwhile", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
        let puts = |path: &str| {
            later();
            scratch.write("aside", &scratch.read("each.src"));
            fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
            later();
        };
        let runs = |name: &str| match name {
            "low" => asks(&scratch, name, &file("data/low")),
            "kept" => asks(&scratch, name, &file("data/kept")),
            NAME => {
                starts.set(starts.get() + 1);
                let mut ran = asks(&scratch, name, &file("data/meanwhile"));
                ran.asked.push(Asked::Alone(file("each.src")));
                ran.asked.push(Asked::Alone(Question::Output("low".into(), "text".into())));
                if starts.get() == 1 {
                    puts("data/meanwhile");
                }
                ran
            }
            _ => {
                puts(if is_again { "data/low" } else { "data/kept" });
                asks(&scratch, name, &file("each.src"))
            }
        };
        let units = vec![unit("low"), unit("kept"), needs(NAME, &["low"]), needs("writer", &["kept", NAME])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
        (0..2).for_each(|_| drop(looks_back(&scratch, &mut plugin)));
        said_of(NAME);
        scratch.write("each.src", "1");
        later();
        starts.set(0);
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        assert_eq!((rounds, starts.get()), (1, if is_again { 2 } else { 1 }), "again {is_again}: {ends:?}");
        let line = format!("{NAME}: data/meanwhile changed while it ran: the next run starts it");
        assert_eq!(said_of(NAME), if is_again { vec![] } else { vec![line] }, "again {is_again}: {ends:?}");
        let ends = looks_back(&scratch, &mut plugin);
        assert_eq!((ends[NAME] == KEPT, said_of(NAME)), (is_again, vec![]), "again {is_again}: {ends:?}");
    }
}

/// Of a unit that may have written anywhere nobody says that what it had read is another one, where that can have come right before
/// its end: that can be its own doing. What comes later is somebody else's, and the run says that.
#[test]
fn what_a_unit_may_have_changed_itself_is_said_only_where_it_came_after_its_end() {
    const NAME: &str = "renames at its end";
    said_of(NAME);
    for is_changed_later in [false, true] {
        let scratch = Scratch::new();
        ["data/own", "data/kept", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
        let puts = |path: &str, text: &str| {
            scratch.write("aside", text);
            fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
        };
        let runs = |name: &str| match name {
            "kept" => asks(&scratch, name, &file("data/kept")),
            NAME => {
                let mut ran = asks(&scratch, name, &file("data/own"));
                ran.asked.push(Asked::Alone(file("each.src")));
                ran.own = Some(Box::new(Own { changed: vec!["/".to_owned()], ..Own::default() }));
                later();
                puts("data/own", &format!("{} once more", scratch.read("each.src")));
                ran
            }
            _ => {
                later();
                puts("data/kept", &scratch.read("each.src"));
                if is_changed_later {
                    puts("data/own", &format!("another {}", scratch.read("each.src")));
                }
                asks(&scratch, name, &file("each.src"))
            }
        };
        let units = vec![unit("kept"), unit(NAME), needs("writer", &["kept", NAME])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
        looks_back(&scratch, &mut plugin);
        said_of(NAME);
        for turn in 1..4 {
            scratch.write("each.src", &turn.to_string());
            later();
            let (rounds, ends) = rounds(&scratch, &mut plugin);
            assert!(rounds == 1 && matches!(ends[NAME], End::Ran(..)), "{is_changed_later}: {rounds} {ends:?}");
            let line = "data/own changed after it had run, and nothing starts twice in one run for that: the next run starts it";
            let wanted = if is_changed_later { vec![format!("{NAME}: {line}")] } else { Vec::new() };
            assert_eq!(said_of(NAME), wanted, "{is_changed_later}, turn {turn}: {ends:?}");
        }
    }
}

/// While a unit runs, what it had read becomes again what it was when an earlier run of it read it. So the next run starts nothing, and
/// the line says that.
#[test]
fn where_an_earlier_result_holds_again_the_run_does_not_say_that_the_next_one_starts_the_unit() {
    const NAME: &str = "reads what comes back";
    said_of(NAME);
    let scratch = Scratch::new();
    scratch.write("data/file", "0");
    let runs = |name: &str| {
        let ran = asks(&scratch, name, &file("data/file"));
        if scratch.read("data/file") == "1" {
            later();
            scratch.write("aside", "0");
            fs::rename(scratch.path("aside"), scratch.path("data/file")).unwrap();
            later();
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit(NAME)], |_, asked| yes(asked), runs);
    looks_back(&scratch, &mut plugin);
    later();
    scratch.write("data/file", "1");
    later();
    said_of(NAME);
    let ends = looks_back(&scratch, &mut plugin);
    assert!(ran_for(&ends[NAME], &file("data/file")), "{ends:?}");
    let line = "data/file changed while it ran: the next run puts back what an earlier run made";
    assert_eq!(said_of(NAME), [format!("{NAME}: {line}")]);
    let ends = looks_back(&scratch, &mut plugin);
    assert!(matches!(&ends[NAME], End::Restored(_)), "{ends:?}");
}

/// Nothing is said of a unit that could not look at a path. Where something that it had read changes after that, that is said.
#[test]
fn a_unit_of_which_nothing_was_said_is_said_where_something_changes_after_the_second_round() {
    const NAME: &str = "looks there and reads";
    said_of(NAME);
    let scratch = Scratch::new();
    ["shut/in", "data/one", "data/two", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
    fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(0o000)).unwrap();
    let puts = |path: &str, text: &str| {
        later();
        scratch.write("aside", text);
        fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
    };
    let runs = |name: &str| match name {
        NAME => {
            let mut ran = asks(&scratch, name, &file("data/two"));
            ran.asked.extend([Asked::Got(file("shut/none"), Answer::Absent), Asked::Alone(file("each.src"))]);
            ran
        }
        "middle" => {
            let ran = asks(&scratch, name, &file("data/one"));
            puts("data/two", &scratch.read("data/one"));
            ran
        }
        _ => {
            puts("data/one", &scratch.read("each.src"));
            asks(&scratch, name, &file("each.src"))
        }
    };
    let units = vec![unit(NAME), needs("middle", &[NAME]), needs("writer", &["middle"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
    (0..2).for_each(|_| drop(looks_back(&scratch, &mut plugin)));
    let mut all = Vec::new();
    said_of(NAME);
    for turn in ["1", "2"] {
        scratch.write("each.src", turn);
        later();
        all.push((rounds(&scratch, &mut plugin).0, said_of(NAME)));
    }
    fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(0o755)).unwrap();
    let what = "changed after all had been decided once more, and one run does that once: the next run decides it";
    let line = || vec![format!("{NAME}: data/two {what}")];
    assert_eq!(all, [(1, line()), (1, line())]);
}

/// A plug-in that tells its user which units the next run starts hears of such a unit too, and the run says no line then.
#[test]
fn the_plug_in_hears_of_what_changed_while_a_unit_ran() {
    const NAME: &str = "is told by the host";
    said_of(NAME);
    let (scratch, heard) = (project(), RefCell::new(Vec::new()));
    let runs = |name: &str| {
        let ran = asks(&scratch, name, &file("data/file"));
        later();
        renames(&scratch, false);
        later();
        ran
    };
    let mut plugin = Closures::new(vec![unit(NAME)], |_, asked| yes(asked), runs);
    plugin.hears_later = Some(Box::new(|units| {
        heard.borrow_mut().extend(units.iter().map(|one| (one.unit.clone(), one.why.clone())));
        Ok(true)
    }));
    looks_back(&scratch, &mut plugin);
    let heard = heard.take();
    let [(unit, Why::Changed { question, .. })] = &heard[..] else { panic!("{heard:?}") };
    assert_eq!((&unit[..], question, said_of(NAME)), (NAME, &file("data/file"), vec![]));
}

/// The reason is the same for each of three units: a file that it had read is another one now. `news` says which of them read it while
/// somebody else changed it, which had it changed after its end, and which changed it itself, so that nobody has to be told. A host
/// that does not look back hears of none of them: its next run finds out.
#[test]
fn a_plug_in_can_tell_what_changed_while_a_unit_ran_from_what_changed_after_it() {
    const NAME: &str = "is told with its news";
    said_of(NAME);
    let wanted = [
        ("meanwhile", serde_json::json!({"kind": "meanwhile", "question": {"file": "data/own"}})),
        ("after", serde_json::json!({"kind": "after", "question": {"file": "data/own"}})),
        ("itself", serde_json::json!({"kind": "nothing"})),
    ];
    for (how, news) in wanted {
        let (scratch, heard) = (Scratch::new(), RefCell::new(Vec::new()));
        ["data/own", "data/kept", "each.src"].iter().for_each(|name| scratch.write(name, "0"));
        let puts = |path: &str| {
            later();
            scratch.write("aside", &format!("{path} for {}", scratch.read("each.src")));
            fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
        };
        let runs = |name: &str| match name {
            "kept" => asks(&scratch, name, &file("data/kept")),
            NAME => {
                let mut ran = asks(&scratch, name, &file("data/own"));
                ran.asked.push(Asked::Alone(file("each.src")));
                if how != "after" {
                    puts("data/own");
                }
                if how == "itself" {
                    ran.own = Some(Box::new(Own { changed: vec!["/".to_owned()], ..Own::default() }));
                } else {
                    later();
                }
                ran
            }
            _ => {
                // Somebody read this in the run, so all is decided once more.
                puts("data/kept");
                if how == "after" {
                    puts("data/own");
                }
                asks(&scratch, name, &file("each.src"))
            }
        };
        let units = vec![unit("kept"), unit(NAME), needs("writer", &["kept", NAME])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
        plugin.hears_later = Some(Box::new(|units| {
            let of = units.iter().filter(|one| one.unit == NAME);
            heard.borrow_mut().extend(of.map(|one| serde_json::to_value(one).unwrap()));
            Ok(true)
        }));
        looks_back(&scratch, &mut plugin);
        scratch.write("each.src", "1");
        later();
        heard.borrow_mut().clear();
        looks_back(&scratch, &mut plugin);
        let units = heard.take();
        let [one] = &units[..] else { panic!("{how}: {units:?}") };
        assert_eq!(one["why"]["changed"]["question"], serde_json::json!({"file": "data/own"}), "{how}: {one}");
        assert_eq!((&one["news"], said_of(NAME)), (&news, vec![]), "{how}: {one}");
        scratch.write("each.src", "2");
        later();
        scratch.drive(&mut plugin);
        assert_eq!(heard.take(), Vec::<serde_json::Value>::new(), "{how}");
    }
}

/// A unit fails, and the run decides all once more for another one. What the failed one sees in part is what it was, so the run says
/// nothing of it. Where another one wrote a file that it had read, after that or while it ran, the run says so and names the file.
#[test]
fn of_a_unit_that_failed_no_run_says_that_what_it_sees_in_part_changed() {
    const NAME: &str = "sees a list and fails";
    said_of(NAME);
    let once = "and nothing starts twice in one run for that: the next run starts it";
    let after = format!("{NAME}: data/own changed after it had run, {once}");
    let meanwhile = format!("{NAME}: data/own changed while it ran: the next run starts it");
    for (when, wanted) in [("never", vec![]), ("after it", vec![after]), ("meanwhile", vec![meanwhile])] {
        let scratch = Scratch::new();
        [("data/own", "0"), ("data/kept", "0"), ("each.src", "1")]
            .iter()
            .for_each(|(name, text)| scratch.write(name, text));
        let puts = |path: &str| {
            later();
            scratch.write("aside", "1");
            fs::rename(scratch.path("aside"), scratch.path(path)).unwrap();
        };
        let (starts, is_first) = (RefCell::new(Vec::new()), Cell::new(true));
        let runs = |name: &str| {
            starts.borrow_mut().push(name.to_owned());
            match name {
                "kept" => asks(&scratch, name, &file("data/kept")),
                NAME => {
                    let mut ran = asks(&scratch, name, &file("data/own"));
                    if when == "meanwhile" && is_first.replace(false) {
                        puts("data/own");
                        later();
                        ran.asked = vec![Asked::Alone(file("data/own"))];
                    }
                    Ran { ended: Ended::Failed, outputs: BTreeMap::new(), ..ran }
                }
                _ => {
                    puts("data/kept");
                    if when == "after it" {
                        puts("data/own");
                    }
                    asks(&scratch, name, &file("each.src"))
                }
            }
        };
        let list = vec![Seen::Got(own("part", "a"), Answer::Found("same".to_owned()))];
        let units = vec![Unit { sees: Some(list), ..unit(NAME) }, unit("kept"), needs("writer", &["kept"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
        let (rounds, ends) = rounds(&scratch, &mut plugin);
        // `writer` waits for `kept`, so `kept` has the longer chain and starts first. `writer` still starts after `NAME`.
        assert_eq!((rounds, starts.take()), (1, ["kept", NAME, "writer"].map(str::to_owned).to_vec()), "{when}");
        assert!(matches!(ends[NAME], End::Failed(..)), "{when}: {ends:?}");
        assert_eq!(said_of(NAME), wanted, "{when}: {ends:?}");
        looks_back(&scratch, &mut plugin);
        assert_eq!(said_of(NAME), Vec::<String>::new(), "{when}");
    }
}

/// Takes what the engine said of putting back `owner`, whose name no other test has.
fn put_back_lines(owner: &str) -> Vec<String> {
    said_of(owner);
    let begin = format!("{owner} is put back");
    SAID.lock().unwrap().extract_if(.., |line| line.starts_with(&begin)).collect()
}

/// Takes what the engine said of starting `owner` again, or of keeping nothing of it, whose name no other test has.
fn again_lines(owner: &str) -> Vec<String> {
    said_of(owner);
    let begin = [format!("{owner} runs again"), format!("{owner} keeps no result")];
    SAID.lock().unwrap().extract_if(.., |line| begin.iter().any(|one| line.starts_with(one))).collect()
}

/// The owner and the writer start together, and the writer writes over the owner's output after the owner wrote it and before
/// the engine hears the owner's end: what the engine reads of that output at that end is the writer's, whether the writer's end
/// comes after it or before it. That record is not used, and nothing is put back from it: the owner starts again in that run
/// once the writer has ended, with one line that names both. Its output then holds its own result, and the next run keeps both.
#[test]
fn an_output_that_another_unit_wrote_over_while_its_owner_ran_is_made_again_in_that_run() {
    for (case, writer_ends_first) in [("its end first", false), ("the writer's end first", true)] {
        let owner = format!("owner of what is written over while it runs, {case}");
        let writer = format!("writes over it while the owner runs, {case}");
        again_lines(&owner);
        put_back_lines(&owner);
        let scratch = Scratch::new();
        [&owner, &writer].iter().for_each(|name| scratch.write(&format!("{name}.src"), "0"));
        let (ran, made) = (RefCell::new(Vec::new()), RefCell::new(None));
        let at = format!("out/{owner}");
        let run = |name: &str| {
            ran.borrow_mut().push(name.to_owned());
            let mut done = asks(&scratch, name, &file(&format!("{name}.src")));
            if name == owner {
                made.borrow_mut().get_or_insert_with(|| scratch.read(&at));
            } else {
                scratch.write(&at, "by the writer");
                done.touched.push(Below { place: String::new(), path: at.clone() });
            }
            done
        };
        let mut plugin = Closures::new(vec![unit(&owner), unit(&writer)], |_, asked| yes(asked), run);
        // Two requests at a time, as Pivot with two workers: both start before the engine hears any end
        plugin.takes = 2;
        if writer_ends_first {
            plugin.slowest = Some(owner.clone());
        }
        let ends = scratch.drive(&mut plugin);
        let made = made.borrow().clone().unwrap();
        assert_eq!(
            ran.borrow()[..2],
            [owner.clone(), writer.clone()],
            "{case}: the scene needs the owner to run first"
        );
        assert_eq!(scratch.read(&at), made, "{case}: {ends:?}");
        assert_eq!(ran.take(), [owner.clone(), writer.clone(), owner.clone()], "{case}: {ends:?}");
        let line = format!("{owner} runs again: {writer} wrote {at}, which is an output of {owner}, while {owner} ran");
        assert_eq!(again_lines(&owner), vec![line], "{case}: {ends:?}");
        assert_eq!(put_back_lines(&owner), Vec::<String>::new(), "{case}");
        let ends = scratch.drive(&mut plugin);
        assert!(ends.values().all(|end| *end == KEPT), "{case}: {ends:?}");
        assert_eq!((ran.take(), scratch.read(&at)), (Vec::new(), made), "{case}");
    }
}

/// The writer makes the directory in which the owner's output lies while the owner runs, as the first of several Pivot stages
/// that write into a directory that is not there yet makes it for all. A directory that it only made held nothing before, so
/// it wrote over nothing below it: each starts once, whichever end the engine hears first, and nothing is said. The same holds
/// for directories made one in the other. A directory that it renamed there, or a file below one that it made, is a write over
/// the owner's output: the owner starts again in that run, as for any other write.
#[test]
fn a_directory_that_another_unit_only_made_while_the_owner_ran_is_no_write_over_its_output() {
    // What the writer does there, the paths that it says, those that it only made, and where the owner's output is.
    type Form = (&'static str, fn(&Scratch, &str), &'static [&'static str], &'static [&'static str], &'static str);
    let new = |path: &str| Below { place: String::new(), path: path.to_owned() };
    let forms: [Form; 4] = [
        ("made", |scratch, _| fs::create_dir(scratch.path("new")).unwrap(), &["new"], &["new"], "new"),
        (
            "made in each other",
            |scratch, _| fs::create_dir_all(scratch.path("a/b/c")).unwrap(),
            &["a", "a/b", "a/b/c"],
            &["a", "a/b", "a/b/c"],
            "a/b/c",
        ),
        (
            "renamed",
            |scratch, owner| {
                scratch.write(&format!(".t/{owner}"), "by the writer");
                fs::rename(scratch.path(".t"), scratch.path("new")).unwrap();
            },
            &[".t", "new"],
            &[],
            "new",
        ),
        (
            "made, and wrote below",
            |scratch, owner| scratch.write(&format!("new/{owner}"), "by the writer"),
            &["new", "new/{owner}"],
            &["new"],
            "new",
        ),
    ];
    for (form, does, says, only_made, folder) in forms {
        for (case, writer_ends_first) in [("its end first", false), ("the writer's end first", true)] {
            let owner = format!("owner in a folder that another one makes, {form}, {case}");
            let writer = format!("makes the folder of another one's output, {form}, {case}");
            again_lines(&owner);
            put_back_lines(&owner);
            let scratch = Scratch::new();
            [&owner, &writer].iter().for_each(|name| scratch.write(&format!("{name}.src"), "0"));
            let ran = RefCell::new(Vec::new());
            let at = format!("{folder}/{owner}");
            let run = |name: &str| {
                ran.borrow_mut().push(name.to_owned());
                let question = file(&format!("{name}.src"));
                if name == owner {
                    let got = World::new(scratch.path("")).answer(&question).unwrap();
                    scratch.write(&at, "by the owner");
                    return with_path(done(name, vec![Asked::Got(question, got)]), "text", &at);
                }
                does(&scratch, &owner);
                let mut done = asks(&scratch, name, &question);
                done.touched = says.iter().map(|path| new(path.replace("{owner}", &owner).as_str())).collect();
                done.only_made = only_made.iter().copied().map(new).collect();
                done
            };
            let mut plugin = Closures::new(vec![unit(&writer), unit(&owner)], |_, asked| yes(asked), run);
            // Two requests at a time, as Pivot with two workers: both start before the engine hears any end
            plugin.takes = 2;
            plugin.slowest = Some(if writer_ends_first { owner.clone() } else { writer.clone() });
            let ends = scratch.drive(&mut plugin);
            let what = format!("{form}, {case}: {ends:?}");
            assert_eq!(ran.borrow()[..2], [writer.clone(), owner.clone()], "{what}: the scene needs the writer first");
            assert_eq!(scratch.read(&at), "by the owner", "{what}");
            if only_made.len() == says.len() {
                assert_eq!(ran.take(), [writer.clone(), owner.clone()], "{what}");
                assert_eq!(again_lines(&owner), Vec::<String>::new(), "{what}");
            } else {
                let path = says.iter().map(|path| path.replace("{owner}", &owner)).rfind(|path| path != ".t").unwrap();
                assert_eq!(ran.take(), [writer.clone(), owner.clone(), owner.clone()], "{what}");
                let line = format!(
                    "{owner} runs again: {writer} wrote {path}, which is an output of {owner}, while {owner} ran"
                );
                assert_eq!(again_lines(&owner), vec![line], "{what}");
            }
            assert_eq!(put_back_lines(&owner), Vec::<String>::new(), "{what}");
            let ends = scratch.drive(&mut plugin);
            assert!(ends.values().all(|end| *end == KEPT), "{form}, {case}: {ends:?}");
            assert_eq!((ran.take(), scratch.read(&at)), (Vec::new(), "by the owner".to_owned()), "{form}, {case}");
        }
    }
}

/// The writer says that it wrote over the output of the owner, which was kept before the writer ended, and declares nothing
/// there itself. The owner is put back in that run, with one line, and the next run keeps both.
#[test]
fn an_output_that_another_unit_says_it_wrote_over_is_put_back_in_that_run() {
    const OWNER: &str = "owner of what is written over once";
    const WRITER: &str = "writes over it once";
    put_back_lines(OWNER);
    let scratch = Scratch::new();
    [format!("{OWNER}.src"), format!("{WRITER}.src")].iter().for_each(|name| scratch.write(name, "0"));
    let starts = Cell::new(0);
    let run = |name: &str| {
        let mut ran = asks(&scratch, name, &file(&format!("{name}.src")));
        if name == WRITER {
            starts.set(starts.get() + 1);
            if scratch.read(&format!("{WRITER}.src")) == "1" {
                scratch.write(&format!("out/{OWNER}"), "over it");
                ran.touched.push(Below { place: String::new(), path: format!("out/{OWNER}") });
            }
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit(OWNER), needs(WRITER, &[OWNER])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let made = scratch.read(&format!("out/{OWNER}"));
    assert_eq!(put_back_lines(OWNER), Vec::<String>::new());
    scratch.write(&format!("{WRITER}.src"), "1");
    later();
    starts.set(0);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read(&format!("out/{OWNER}")), made, "{ends:?}");
    assert_eq!(starts.get(), 1, "{ends:?}");
    let line = format!("{OWNER} is put back: {WRITER} wrote out/{OWNER}, which is an output of {OWNER}");
    assert_eq!(put_back_lines(OWNER), vec![line], "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(scratch.read(&format!("out/{OWNER}")), made);
}

/// The writer writes over the output of the owner and then reads what it wrote there, so each put-back changes what it read and
/// it starts again. Each run ends, the owner's output holds the owner's result at its end, the writer starts twice at most in a
/// run, and the second put-back says that nothing starts again for the owner.
#[test]
fn two_units_that_write_one_file_by_turns_end_each_run_with_the_owners_result() {
    const OWNER: &str = "owner of what is written by turns";
    const WRITER: &str = "writes over it by turns";
    put_back_lines(OWNER);
    let scratch = Scratch::new();
    scratch.write(&format!("{OWNER}.src"), "0");
    let starts = Cell::new(0);
    let run = |name: &str| {
        if name == OWNER {
            return asks(&scratch, name, &file(&format!("{name}.src")));
        }
        starts.set(starts.get() + 1);
        assert!(starts.get() < 20, "the run does not end");
        let at = format!("out/{OWNER}");
        scratch.write(&at, &format!("by the writer, {}", starts.get()));
        let mut ran = asks(&scratch, name, &file(&at));
        ran.touched.push(Below { place: String::new(), path: at });
        ran
    };
    let mut plugin = Closures::new(vec![unit(OWNER), needs(WRITER, &[OWNER])], |_, asked| yes(asked), run);
    let mut made = None;
    for turn in 1..4 {
        starts.set(0);
        let ends = scratch.drive(&mut plugin);
        let now = scratch.read(&format!("out/{OWNER}"));
        assert!(!now.starts_with("by the writer"), "turn {turn}: the owner's output holds {now:?}: {ends:?}");
        let first = made.get_or_insert_with(|| now.clone()).clone();
        assert_eq!(first, now, "turn {turn}");
        assert!((1..=2).contains(&starts.get()), "turn {turn}: the writer started {} times: {ends:?}", starts.get());
        let lines = put_back_lines(OWNER);
        assert!(!lines.is_empty(), "turn {turn}: no line: {ends:?}");
        if starts.get() == 2 {
            assert!(
                lines.last().unwrap().contains("nothing starts again for it in this run"),
                "turn {turn}: {lines:?}"
            );
        }
    }
}

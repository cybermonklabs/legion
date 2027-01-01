//! An output that is a symbolic link (contract, case 50). The rule: it is kept as the link, and its text is the output. What
//! it leads to is not kept with it: where that is no output of its unit, the unit has it as one more question, as a reader
//! of the output gets it. A link in a directory that is an output is kept as its text alone, and whoever reads through it
//! has a question of its own. Nothing is ever put back through a link.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::engine::Engine;
use incremental::message::{Asked, PutAnswer, Question, Ran, Step, ToPut, Unit};
use incremental::store::Maker;
use incremental::world::World;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};
use std::thread::sleep;
use std::time::Duration;

/// Where the link at this path leads, as its text says, or why it is no link.
fn link_at(path: &Path) -> Result<PathBuf, String> {
    match fs::symlink_metadata(path) {
        Ok(there) if there.is_symlink() => fs::read_link(path).map_err(|error| error.to_string()),
        Ok(there) => Err(format!("{} is no link: {:?}", path.display(), there.file_type())),
        Err(error) => Err(format!("{}: {error}", path.display())),
    }
}

/// Takes away whatever stands at `path`: a file, a link or a directory.
fn clear(scratch: &Scratch, path: &str) {
    let at = scratch.path(path);
    match fs::symlink_metadata(&at) {
        Ok(there) if there.is_dir() => fs::remove_dir_all(&at).unwrap(),
        Ok(_) => fs::remove_file(&at).unwrap(),
        Err(_) => {}
    }
}

/// Makes `path` a link to `to`, whatever stands there.
fn link(scratch: &Scratch, to: impl AsRef<Path>, path: &str) {
    clear(scratch, path);
    symlink(to, scratch.path(path)).unwrap();
}

/// Settles all units again, with the time that a change needs to be seen.
fn again(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, End> {
    sleep(Duration::from_millis(60));
    scratch.drive(plugin)
}

/// A unit that made this output, and asked these questions.
fn made(name: &str, asked: &[&str], outputs: &[&str]) -> Ran {
    let ran = done(name, asked.iter().map(|path| Asked::Alone(file(path))).collect());
    outputs.iter().fold(ran, |ran, path| with_path(ran, path, path))
}

/// `u` makes `a.txt` and `b.txt`, a link to it. Where `a.txt` was changed by hand or `b.txt` is gone, both are put back, and
/// `b.txt` is the link, which shows what `a.txt` has.
#[test]
fn a_link_to_another_output_of_its_unit_is_put_back_as_the_link() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("a.txt", &scratch.read("s.txt"));
        link(&scratch, "a.txt", "b.txt");
        made(name, &["s.txt"], &["a.txt", "b.txt"])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("s.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.txt", "edited");
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["u"], RESTORED);
    assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("a.txt")));
    assert_eq!(scratch.read("b.txt"), "one");
    fs::remove_file(scratch.path("b.txt")).unwrap();
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["u"], RESTORED);
    assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("a.txt")));
    assert_eq!(again(&scratch, &mut plugin)["u"], KEPT);
}

/// `w` makes `c.txt`, `u` makes `b.txt`, a link to it, and `v` reads `b.txt`. Once `c.txt` came out different, `b.txt` is
/// still the link and shows the new content; `u` runs, as what its output gives a reader is not what it was, and `v` runs.
#[test]
fn a_link_to_an_output_of_another_unit_stays_the_link_and_its_unit_and_reader_run() {
    let scratch = Scratch::new();
    let run = |name: &str| match name {
        "w" => {
            scratch.write("c.txt", &scratch.read("s.txt"));
            made(name, &["s.txt"], &["c.txt"])
        }
        "u" => {
            link(&scratch, "c.txt", "b.txt");
            made(name, &[], &["b.txt"])
        }
        _ => {
            scratch.write("v.txt", &scratch.read("b.txt"));
            made(name, &["b.txt"], &["v.txt"])
        }
    };
    let units = vec![unit("w"), needs("u", &["w"]), needs("v", &["u"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.write("s.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("s.txt", "two");
    let ends = again(&scratch, &mut plugin);
    assert!(ran_for(&ends["w"], &file("s.txt")), "{ends:?}");
    assert!(ran_for(&ends["u"], &file("c.txt")), "{ends:?}");
    assert!(matches!(ends["v"], End::Ran(..)), "{ends:?}");
    assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("c.txt")));
    assert_eq!(scratch.read("v.txt"), "two");
    let ends = again(&scratch, &mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// Two checkouts `a` and `b` with one store. `u` makes `b.txt` a link to `a.txt` by its whole path, which names the
/// checkout. In `b`, where `a.txt` has the same content, `b.txt` does not lead into `a`: `u` knows where it is, and runs.
#[test]
fn a_link_by_a_whole_path_into_the_project_does_not_lead_into_another_checkout() {
    let scratch = Scratch::new();
    let mut ends = Vec::new();
    for checkout in ["a", "b"] {
        scratch.write(&format!("{checkout}/a.txt"), "the same");
        let root = scratch.path(checkout).canonicalize().unwrap();
        let run = |name: &str| {
            let _ = fs::remove_file(root.join("b.txt"));
            symlink(root.join("a.txt"), root.join("b.txt")).unwrap();
            made(name, &[], &["b.txt"])
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        for _ in 0..if checkout == "a" { 2 } else { 1 } {
            sleep(Duration::from_millis(60));
            let world = World::new(root.clone());
            let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
            ends.push(drive(&mut engine, &[], 1).unwrap().remove("u").unwrap());
        }
        assert_eq!(link_at(&root.join("b.txt")), Ok(root.join("a.txt")), "{checkout}: {ends:?}");
    }
    assert_eq!(ends[1], KEPT, "{ends:?}");
    assert!(ran_for(&ends[2], &Question::Place(String::new())), "{ends:?}");
}

/// `u` reads `a.txt`, which its plug-in named before, and makes `b.txt`, a link to it. While it runs, somebody else changes `a.txt` and
/// changes it back. The engine looks at what the link leads to when `u` ended, and that says nothing of what `u` read.
#[test]
fn what_a_link_leads_to_at_the_end_does_not_say_what_its_unit_read() {
    let scratch = Scratch::new();
    scratch.write("a.txt", "one");
    sleep(Duration::from_millis(60));
    let run = |name: &str| {
        scratch.write("a.txt", "two");
        sleep(Duration::from_millis(60));
        scratch.write("a.txt", "one");
        link(&scratch, "a.txt", "b.txt");
        made(name, &[], &["b.txt"])
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [file("a.txt")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let ends = again(&scratch, &mut plugin);
    assert!(ran_without(&ends["u"], "incomplete/changed", "changed while it ran"), "{ends:?}");
}

/// `u` makes `b.txt`, a link to `a.txt`, which no unit makes. Once `a.txt` is gone the link leads nowhere: `u` runs, and fails
/// as for any output that is not there, as a run from nothing does.
#[test]
fn a_link_that_leads_nowhere_is_no_output() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        link(&scratch, "a.txt", "b.txt");
        made(name, &[], &["b.txt"])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_file(scratch.path("a.txt")).unwrap();
    for when in ["once it is gone", "the run after that"] {
        let ends = again(&scratch, &mut plugin);
        let why = "it says that it made b.txt, which is not there";
        assert!(matches!(&ends["u"], End::Failed(_, word) if word.contains(why)), "{when}: {ends:?}");
        assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("a.txt")), "{when}");
    }
}

/// `u` makes `b.txt`, a link out of the project. What it leads to changes: `u` runs, and `b.txt` is still the link.
#[test]
fn a_link_out_of_the_project_runs_its_unit_when_what_it_leads_to_changed() {
    let scratch = Scratch::new();
    let outside = scratch.path("../outside.txt");
    let run = |name: &str| {
        link(&scratch, "../outside.txt", "b.txt");
        made(name, &[], &["b.txt"])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    fs::write(&outside, "one").unwrap();
    runs_then_keeps(&scratch, &mut plugin);
    fs::write(&outside, "two").unwrap();
    let ends = again(&scratch, &mut plugin);
    assert!(ran_for(&ends["u"], &file("../outside.txt")), "{ends:?}");
    assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("../outside.txt")));
    assert_eq!(scratch.read("b.txt"), "two");
    assert_eq!(fs::read_to_string(&outside).unwrap(), "two");
}

/// `u` makes `moved`, a link to the directory `sub`. It is put back as the link, and `u` runs once what is in `sub` changed.
#[test]
fn a_link_to_a_directory_is_put_back_as_the_link() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        link(&scratch, "sub", "moved");
        made(name, &[], &["moved"])
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.write("sub/a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_file(scratch.path("moved")).unwrap();
    assert_eq!(again(&scratch, &mut plugin)["u"], RESTORED);
    assert_eq!(link_at(&scratch.path("moved")), Ok(PathBuf::from("sub")));
    assert_eq!(names(&scratch.path("sub")), ["a.txt"]);
    scratch.write("sub/a.txt", "two");
    let ends = again(&scratch, &mut plugin);
    assert!(ran_for(&ends["u"], &Question::Tree("sub".to_owned())), "{ends:?}");
    assert_eq!(scratch.read("moved/a.txt"), "two");
}

/// What stands at `moved` as `u` and `v` come together ([`a_link_that_comes_back_first`]).
#[derive(Clone, Copy, Debug, PartialEq)]
enum Link {
    There,
    Gone,
    Elsewhere,
}

/// `u` makes `moved`, a link to the directory `sub`, and `moved/x.txt` through it, under these names. `v` makes `sub/x.txt`,
/// which is the same file. Each has a result from a build of its own. Then `moved` is as `link_is` says, and both come in one
/// build, in which only the first of them can have the file.
fn a_link_that_comes_back_first(link_is: Link, [link_name, file_name]: [&str; 2]) {
    let scratch = Scratch::new();
    let run = |name: &str| {
        fs::create_dir_all(scratch.path("sub")).unwrap();
        scratch.write("sub/x.txt", "x");
        if name == "v" {
            return made(name, &[], &["sub/x.txt"]);
        }
        link(&scratch, "sub", "moved");
        with_path(with_path(done(name, Vec::new()), link_name, "moved"), file_name, "moved/x.txt")
    };
    let build = |units: Vec<Unit>| again(&scratch, &mut Closures::new(units, |_, asked| yes(asked), run));
    for name in ["v", "u"] {
        assert!(matches!(build(vec![unit(name)])[name], End::Ran(..)), "{name}");
        assert_eq!(build(vec![unit(name)])[name], KEPT, "{name}");
    }
    match link_is {
        Link::There => {}
        Link::Gone => fs::remove_file(scratch.path("moved")).unwrap(),
        Link::Elsewhere => {
            scratch.write("other/x.txt", "a person's");
            link(&scratch, "other", "moved");
        }
    }
    let ends = build(vec![unit("u"), needs("v", &["u"])]);
    if link_is == Link::Elsewhere {
        let other = names(&scratch.path("other"));
        assert_eq!(other, ["x.txt"], "--> LOST FILE: something of the person's other/x.txt moved: {ends:?}");
        let read = fs::read_to_string(scratch.path("other/x.txt"));
        let what = "--> LOST FILE: the person's other/x.txt is not as it was";
        assert_eq!(read.ok().as_deref(), Some("a person's"), "{what}: {ends:?}");
    }
    let aside: Vec<String> = names(&scratch.path("sub")).into_iter().filter(|name| name != "x.txt").collect();
    assert!(
        aside.is_empty(),
        "the link is {link_is:?}: what a result of v left at sub/x.txt is set aside as somebody's: {aside:?}; {ends:?}"
    );
    let aside: Vec<String> = names(&scratch.path("")).into_iter().filter(|name| name.contains(".saved-")).collect();
    assert!(
        aside.is_empty(),
        "the link is {link_is:?}: something of the engine's own is set aside as somebody's: {aside:?}; {ends:?}"
    );
    assert_eq!(ends["u"], if link_is == Link::There { KEPT } else { RESTORED }, "the link is {link_is:?}: {ends:?}");
    let said = format!("{:?}", ends["v"]);
    assert!(!ends["v"].is_good() && said.contains("an output of u too"), "the link is {link_is:?}: {ends:?}");
}

/// Also where the link is gone and `u` puts it back, as `moved/x.txt` led nowhere before that. What the engine saw at
/// `moved/x.txt` before the link came back says nothing about what is at its end after that: `sub/x.txt`, which a result of
/// `v` left, goes for the output and is no file of somebody's.
#[test]
fn an_output_by_a_link_that_is_put_back_first_is_where_the_link_leads() {
    a_link_that_comes_back_first(Link::There, ["moved", "moved/x.txt"]);
    a_link_that_comes_back_first(Link::Gone, ["moved", "moved/x.txt"]);
}

/// Where the link led to `other` before it came back, and a person has `other/x.txt`, that file stays as it is, and nothing of
/// it moves: the output comes where the link leads after that.
#[test]
fn an_output_by_a_link_that_led_elsewhere_leaves_what_a_person_has_there() {
    a_link_that_comes_back_first(Link::Elsewhere, ["moved", "moved/x.txt"]);
}

/// Where the name of the output below the link comes first, the link still comes back before it: else that output would make a
/// directory of its own in the link's place, which the link would find there as somebody's.
#[test]
fn an_output_below_a_link_comes_back_after_the_link_whatever_their_names() {
    a_link_that_comes_back_first(Link::Gone, ["b", "a"]);
}

/// `u` makes the directory `out`, which holds links: up and out of it, deeper, nowhere, and by a whole path. `reads` reads
/// `out/dir/link`. Once what that leads to changed, `reads` runs and `u` does not: a link in a directory is its text, which a
/// run from nothing makes the same. Where `out` is gone, it is put back with each link as it was.
#[test]
fn a_reader_through_a_link_in_a_directory_output_runs_and_its_maker_does_not() {
    let scratch = Scratch::new();
    let whole = scratch.path("").canonicalize().unwrap().join("a.txt");
    let links: [(&str, PathBuf); 4] = [
        ("out/l", "../a.txt".into()),
        ("out/dir/link", "../../a.txt".into()),
        ("out/n", "nowhere".into()),
        ("out/abs", whole),
    ];
    let run = |name: &str| {
        if name == "reads" {
            scratch.write("reads.txt", &scratch.read("out/dir/link"));
            return made(name, &["out/dir/link"], &["reads.txt"]);
        }
        let _ = fs::remove_dir_all(scratch.path("out"));
        fs::create_dir_all(scratch.path("out/dir")).unwrap();
        scratch.write("out/f", "f");
        for (path, to) in &links {
            symlink(to, scratch.path(path)).unwrap();
        }
        made(name, &[], &["out"])
    };
    let mut plugin = Closures::new(vec![unit("u"), needs("reads", &["u"])], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.txt", "two");
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
    assert!(ran_for(&ends["reads"], &file("out/dir/link")), "{ends:?}");
    assert_eq!(scratch.read("reads.txt"), "two");
    fs::remove_dir_all(scratch.path("out")).unwrap();
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["u"], RESTORED, "{ends:?}");
    assert_eq!(ends["reads"], KEPT, "{ends:?}");
    for (path, to) in &links {
        assert_eq!(link_at(&scratch.path(path)).as_ref(), Ok(to), "{path}");
    }
    assert_eq!(scratch.read("out/f"), "f");
}

/// What stands where an output has to be: a file, another link or a directory.
const OVER: [&str; 3] = ["a file", "another link", "a directory"];

fn put_over(scratch: &Scratch, path: &str, over: &str) {
    clear(scratch, path);
    match over {
        "a file" => scratch.write(path, "junk"),
        "another link" => symlink("c.txt", scratch.path(path)).unwrap(),
        _ => scratch.write(&format!("{path}/inside"), "junk"),
    }
}

/// `u` makes `b.txt`, a link to `a.txt`, and `f` makes `f.txt`, a file. Where a file or another link stands in their
/// place now, each comes back as it was made, and nothing is written through a link: `a.txt` and `c.txt` keep what they
/// had. Where a link stands in the place of the file, `f` comes back where the host answers "put" for that place, which says
/// that what stands there may go, a link too. Where the host has no word for it, `f` runs, as the engine can't tell that
/// link from one that an engine made before it kept a link as itself. Where a directory stands in their place, neither
/// comes back: that directory is nobody's that the engine knows, and it stays with all that is in it
/// (`tests/user_files.rs`).
#[test]
fn an_output_put_back_over_what_stands_there_now_never_writes_through_a_link() {
    for says_put in [false, true] {
        put_back_over_each(says_put);
    }
}

fn put_back_over_each(says_put: bool) {
    let scratch = Scratch::new();
    let run = |name: &str| {
        if name == "u" {
            link(&scratch, "a.txt", "b.txt");
            return made(name, &[], &["b.txt"]);
        }
        clear(&scratch, "f.txt");
        scratch.write("f.txt", &scratch.read("a.txt"));
        made(name, &["a.txt"], &["f.txt"])
    };
    let mut plugin = Closures::new(vec![unit("u"), unit("f")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    scratch.write("c.txt", "C");
    runs_then_keeps(&scratch, &mut plugin);
    if says_put {
        says(&mut plugin, PutAnswer::Put);
    }
    for over in OVER {
        put_over(&scratch, "b.txt", over);
        put_over(&scratch, "f.txt", over);
        let ends = again(&scratch, &mut plugin);
        if over == "a directory" {
            for name in ["u", "f"] {
                let is_dir = matches!(&ends[name], End::Unplaced(unplaced) if unplaced.error == "Is a directory");
                assert!(is_dir, "{over}: {ends:?}");
            }
            let kept = ["b.txt/inside", "f.txt/inside", "a.txt", "c.txt"].map(|path| scratch.read(path));
            assert_eq!(kept, ["junk", "junk", "one", "C"], "{over}");
            continue;
        }
        assert_eq!(ends["u"], RESTORED, "{over}: {ends:?}");
        if over == "another link" && !says_put {
            assert!(ran_without(&ends["f"], "output/output_link", "is a symbolic link now"), "{over}: {ends:?}");
        } else {
            assert_eq!(ends["f"], RESTORED, "{over}: {ends:?}");
        }
        assert_eq!(link_at(&scratch.path("b.txt")), Ok(PathBuf::from("a.txt")), "{over}");
        assert!(link_at(&scratch.path("f.txt")).is_err(), "{over}");
        let texts = ["f.txt", "a.txt", "c.txt"].map(|path| scratch.read(path));
        assert_eq!(texts, ["one", "one", "C"], "{over}");
    }
}

/// The host answers this for each output that would be put back.
fn says(plugin: &mut Closures, answer: PutAnswer) {
    plugin.before_put = Some(Box::new(move |_: &str, puts: &[ToPut]| vec![answer.clone(); puts.len()]));
}

/// `d` makes the directory `out`. Then a link stands in its place, to nothing, to a directory of somebody with another
/// file, or to a file. Where the host answers "put", the directory comes back in place of the link. Where it has no word,
/// `d` runs. Where it refuses, the link stays, and `d` fails. A status says each of them before. What the link leads to is
/// as it was in each case.
#[test]
fn a_directory_comes_back_over_a_link_only_where_the_host_says_so() {
    let refuses = || PutAnswer::Refuse("out is kept".to_owned());
    for answer in [None, Some(PutAnswer::Put), Some(refuses())] {
        for to in ["nowhere", "moved", "c.txt"] {
            let scratch = Scratch::new();
            let run = |name: &str| {
                clear(&scratch, "out");
                scratch.write("out/one.txt", &scratch.read("s.txt"));
                made(name, &["s.txt"], &["out"])
            };
            let mut plugin = Closures::new(vec![unit("d")], |_, asked| yes(asked), run);
            scratch.write("s.txt", "one");
            scratch.write("c.txt", "C");
            runs_then_keeps(&scratch, &mut plugin);
            scratch.write("moved/one.txt", "mine");
            link(&scratch, to, "out");
            if let Some(answer) = answer.clone() {
                says(&mut plugin, answer);
            }
            sleep(Duration::from_millis(60));
            let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
            assert_eq!(link_at(&scratch.path("out")), Ok(PathBuf::from(to)), "a status writes nothing");
            let ends = scratch.drive(&mut plugin);
            let said = format!("{answer:?}, {to}: {now:?}, {ends:?}");
            let stays = match &answer {
                None => {
                    assert!(matches!(now["d"], Now::Runs(_)), "{said}");
                    assert!(ran_without(&ends["d"], "output/output_link", "is a symbolic link now"), "{said}");
                    false
                }
                Some(PutAnswer::Refuse(_)) => {
                    assert!(matches!(&now["d"], Now::Unplaced(no) if no.step == Step::Refused), "{said}");
                    assert!(matches!(&ends["d"], End::Unplaced(no) if no.step == Step::Refused), "{said}");
                    true
                }
                Some(_) => {
                    assert!(
                        matches!(&now["d"], Now::Restores(_, names, elsewhere) if elsewhere.is_empty() && names == &["out"]),
                        "{said}"
                    );
                    assert_eq!(ends["d"], RESTORED, "{said}");
                    false
                }
            };
            if stays {
                assert_eq!(link_at(&scratch.path("out")), Ok(PathBuf::from(to)), "{said}");
            } else {
                assert!(link_at(&scratch.path("out")).is_err(), "{said}");
                assert_eq!(scratch.read("out/one.txt"), "one", "{said}");
            }
            assert_eq!((scratch.read("moved/one.txt"), scratch.read("c.txt")), ("mine".to_owned(), "C".to_owned()));
            assert!(fs::symlink_metadata(scratch.path("nowhere")).is_err(), "{said}");
        }
    }
}

/// Settles all units with an engine that knows the host's checkouts in `cache` where `checkouts` says so.
fn with_checkouts(scratch: &Scratch, plugin: &mut Closures, checkouts: bool) -> BTreeMap<String, End> {
    sleep(Duration::from_millis(60));
    let dirs = if checkouts { vec![scratch.path("cache")] } else { Vec::new() };
    plugin.root = Some(scratch.path(""));
    let world = World::new(scratch.path("")).checking_out(dirs);
    let mut engine = Engine::new(world, scratch.store(), Some(plugin), Maker::default()).unwrap();
    drive(&mut engine, &[], 4).unwrap()
}

/// `f` makes the file `f.txt`. The host's checkout puts a link to the file of its cache in its place, and somebody writes
/// other bytes through it into that file. The engine puts `f.txt` back over the link, a file again, and writes nothing into
/// the cache. An engine that does not know the cache can't tell that link from a unit's, and runs `f`, as this host has no
/// word for that place either.
#[test]
fn an_output_is_put_back_over_a_checkout_of_the_host_whose_file_changed() {
    for checkouts in [true, false] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            clear(&scratch, "f.txt");
            scratch.write("f.txt", &scratch.read("s.txt"));
            made(name, &["s.txt"], &["f.txt"])
        };
        let mut plugin = Closures::new(vec![unit("f")], |_, asked| yes(asked), run);
        scratch.write("s.txt", "one");
        with_checkouts(&scratch, &mut plugin, checkouts);
        assert_eq!(with_checkouts(&scratch, &mut plugin, checkouts)["f"], KEPT);
        scratch.write("cache/on/e", "wrong");
        link(&scratch, scratch.path("cache/on/e"), "f.txt");
        let ends = with_checkouts(&scratch, &mut plugin, checkouts);
        if checkouts {
            assert_eq!(ends["f"], RESTORED, "{ends:?}");
        } else {
            assert!(ran_without(&ends["f"], "output/output_link", "is a symbolic link now"), "{ends:?}");
        }
        assert!(link_at(&scratch.path("f.txt")).is_err(), "{checkouts}");
        assert_eq!((scratch.read("f.txt"), scratch.read("cache/on/e")), ("one".to_owned(), "wrong".to_owned()));
    }
}

/// `f` ends with `f.txt` a link into the host's cache, as a checkout by link puts it there. The output is that content, as
/// with a copy: once `f.txt` is gone it comes back as a file. An engine that does not know the cache keeps the link.
#[test]
fn an_output_that_is_a_checkout_of_the_host_is_kept_as_its_content() {
    for checkouts in [true, false] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write("cache/on/e", &scratch.read("s.txt"));
            link(&scratch, scratch.path("cache/on/e"), "f.txt");
            made(name, &["s.txt"], &["f.txt"])
        };
        let mut plugin = Closures::new(vec![unit("f")], |_, asked| yes(asked), run);
        scratch.write("s.txt", "one");
        with_checkouts(&scratch, &mut plugin, checkouts);
        assert_eq!(with_checkouts(&scratch, &mut plugin, checkouts)["f"], KEPT);
        fs::remove_file(scratch.path("f.txt")).unwrap();
        let ends = with_checkouts(&scratch, &mut plugin, checkouts);
        assert_eq!(ends["f"], RESTORED, "{ends:?}");
        assert_eq!(link_at(&scratch.path("f.txt")).is_err(), checkouts, "{checkouts}");
        assert_eq!(scratch.read("f.txt"), "one");
    }
}

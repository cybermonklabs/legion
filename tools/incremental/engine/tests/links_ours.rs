//! The engine writes, moves and deletes in more ways than where it puts a result back from the store: it takes away what older
//! results left, a check changes a file of the project and puts it back, a new engine takes away what a killed one left, and
//! no file of the project may stay half written. In none of these ways may it write through a link that a result left. A link of somebody's
//! own leads on, as `out -> /big/disk` does. Where a link leads to a file whose content no result had there, nothing is written
//! over or deleted, and one line names the link.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Output, PutAnswer, Ran, ToPut, Unit};
use incremental::place::Below;
use incremental::store::{Maker, Store};
use incremental::world::World;
use std::cell::RefCell;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::path::{Path, PathBuf};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// What the engine said beside the results since this was asked last, in this thread.
fn told() -> Vec<String> {
    TOLD.take()
}

/// What is in this file, or nothing where nothing is there.
fn text(path: &Path) -> Option<String> {
    fs::read(path).ok().map(|bytes| String::from_utf8_lossy(&bytes).into_owned())
}

/// How a unit ended, in one word.
fn word(end: &End) -> &'static str {
    match end {
        End::Kept(_) => "kept",
        End::Restored(_) => "restored",
        End::Ran(..) => "ran",
        _ => "failed",
    }
}

/// Units that say themselves what they make, each in its file `says/<unit>`: `path` is a file with the text `the same`, or with
/// the one after ` = `, `dir/: a b` a directory with such files, and `path -> to` a link. More than one are separated by `, `.
struct Says<'s> {
    scratch: &'s Scratch,
    /// What somebody does as the plug-in is asked about this unit for the first time in a run: right before what an older result
    /// of the unit left goes.
    before_put: Option<(&'static str, &'s dyn Fn())>,
}

impl<'s> Says<'s> {
    fn new(scratch: &'s Scratch) -> Self {
        Self { scratch, before_put: None }
    }

    /// One run in which the units say this. Gives how each ended, in one word each.
    fn drive(&self, says: &[(&'static str, &str)]) -> String {
        let ends = self.with(says, |engine| drive::drive(engine, &[], 1).unwrap());
        ends.iter().map(|(unit, end)| format!("{unit} {}", word(end))).collect::<Vec<_>>().join(", ")
    }

    fn with<T>(&self, says: &[(&'static str, &str)], does: impl FnOnce(&mut Engine) -> T) -> T {
        let scratch = self.scratch;
        aside::tell_by(|line| {
            eprintln!("{line}");
            TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
        });
        says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
        let units: Vec<Unit> = says.iter().map(|(name, _)| unit(name)).collect();
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| self.run(name));
        plugin.root = Some(scratch.path(""));
        if let Some((of, does)) = self.before_put {
            let mut once = Some(does);
            plugin.before_put = Some(Box::new(move |name: &str, puts: &[ToPut]| {
                if name == of
                    && let Some(does) = once.take()
                {
                    does();
                }
                vec![PutAnswer::Put; puts.len()]
            }));
        }
        let store = Store::open_to_run(&scratch.store_dir()).unwrap();
        let maker = Maker { version: "1".to_owned(), ..Maker::default() };
        does(&mut Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap())
    }

    fn run(&self, name: &str) -> Ran {
        let scratch = self.scratch;
        let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
        for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
            let path = if let Some((path, to)) = one.split_once(" -> ") {
                let at = scratch.path(path);
                fs::create_dir_all(at.parent().unwrap()).unwrap();
                let _ = fs::remove_file(&at);
                symlink(to, &at).unwrap();
                path
            } else if let Some((dir, files)) = one.split_once("/: ") {
                files.split(' ').for_each(|one| scratch.write(&format!("{dir}/{one}"), "the same"));
                dir
            } else {
                let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
                scratch.write(path, text);
                path
            };
            let path = Below { place: String::new(), path: path.to_owned() };
            ran.outputs.insert(format!("output {number}"), Output::Path(path));
        }
        ran
    }
}

/// The line that names the link, where what `b` left behind it stays.
const STAYS_BEHIND_D: &str = "out/d/x, which a result of b left, stays: out/d is a symbolic link to ../keep";

/// `b` had the file `out/d/x` once, and `far/b` since then. `a` had `far/a` once, then the link `out/d -> ../keep`, and `far/a`
/// again: so the link is what a result left. Behind it lies `keep/x` of somebody, with the very text that `b` had there.
fn left_behind_a_link(scratch: &Scratch, says: &Says) {
    scratch.write("keep/x", "the same");
    says.drive(&[("a", "far/a"), ("b", "out/d/x")]);
    fs::remove_dir_all(scratch.path("out/d")).unwrap();
    says.drive(&[("a", "out/d -> ../keep"), ("b", "far/b")]);
    let back = says.drive(&[("a", "far/a"), ("b", "far/b")]);
    assert!(scratch.path("out/d").is_symlink(), "UNKNOWN: the link that `a` left is not there: {back}");
}

/// As `b` is put back, `out/d/x` is what its older result left by the path, though not by where it lies. Only the link on the way
/// keeps the file of somebody from going: it stays, and one line names the link.
#[test]
fn a_file_behind_a_link_that_a_result_left_stays_with_a_line() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    left_behind_a_link(&scratch, &says);
    fs::remove_file(scratch.path("far/b")).unwrap();
    told();
    let ends = says.drive(&[("a", "far/a"), ("b", "far/b")]);
    let said = told();
    assert_eq!(text(&scratch.path("keep/x")).as_deref(), Some("the same"), "{ends}; said {said:?}");
    assert_eq!(said, [STAYS_BEHIND_D], "{ends}");
    assert_eq!(ends, "a kept, b restored");
}

/// The same where the project does not have `b` any more, and what it left goes for that. The line may name the link as a
/// symbolic link, or as what a result of `a` left, by which `out/d/x` may be another file.
#[test]
fn a_file_behind_a_link_that_a_result_left_stays_where_its_unit_is_gone() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    left_behind_a_link(&scratch, &says);
    told();
    let went = says.with(&[("a", "far/a")], |engine| engine.clear_gone(&["b".to_owned()].into()).unwrap());
    let said = told();
    assert_eq!(text(&scratch.path("keep/x")).as_deref(), Some("the same"), "{went} went; said {said:?}");
    let names_the_link = |line: &String| line.starts_with("out/d/x, which a result of b left, stays: out/d ");
    assert!(said.len() == 1 && names_the_link(&said[0]), "{went} went; said {said:?}");
    assert_eq!((went, scratch.path("far/b").exists()), (1, false), "what `b` left elsewhere goes");
}

/// Somebody has `out` as a link of his own to a directory elsewhere, as to a larger disk, with a file of his in it. What `b` has
/// comes back there, and the link and his file stay as they are. What an older result of `b` left there stays too, as nobody can
/// tell what else leads there, and one line names the link.
#[test]
fn a_link_of_somebody_above_the_outputs_leads_on() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    scratch.write("big/out/own", "somebody's");
    symlink("big/out", scratch.path("out")).unwrap();
    says.drive(&[("b", "out/x")]);
    says.drive(&[("b", "out/y")]);
    fs::remove_file(scratch.path("out/y")).unwrap();
    told();
    let ends = says.drive(&[("b", "out/y")]);
    let said = told();
    let at = |path: &str| text(&scratch.path(path));
    assert_eq!(fs::read_link(scratch.path("out")).ok(), Some(PathBuf::from("big/out")), "{ends}; said {said:?}");
    let there = [at("big/out/own"), at("big/out/y"), at("big/out/x")];
    let wanted = ["somebody's", "the same", "the same"].map(|text| Some(text.to_owned()));
    assert_eq!(there, wanted, "{ends}; said {said:?}");
    assert_eq!(said, ["out/x, which a result of b left, stays: out is a symbolic link to big/out"], "{ends}");
    assert_eq!(ends, "b restored");
}

/// Somebody put a link of his own where an older result of `b` had a file, to a file of his with the same text. It is no file that
/// a result left: it stays a link, and his file stays.
#[test]
fn a_link_of_somebody_at_the_place_of_an_older_output_stays() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("b", "out/x")]);
    says.drive(&[("b", "out/y")]);
    scratch.write("big/x", "the same");
    fs::remove_file(scratch.path("out/x")).unwrap();
    symlink("../big/x", scratch.path("out/x")).unwrap();
    fs::remove_file(scratch.path("out/y")).unwrap();
    told();
    let ends = says.drive(&[("b", "out/y")]);
    let said = told();
    assert_eq!(fs::read_link(scratch.path("out/x")).ok(), Some(PathBuf::from("../big/x")), "{ends}; said {said:?}");
    assert_eq!(text(&scratch.path("big/x")).as_deref(), Some("the same"), "{ends}; said {said:?}");
    assert_eq!(ends, "b restored", "said {said:?}");
}

/// What `b` left is the file `out/d/x`, or the whole directory `out/w`. Right before it goes, while the plug-in is asked about `b`,
/// a link comes on the way to it: a unit that runs meanwhile, or somebody, moves the directory away and puts in its place a link to
/// a directory with the same files. The engine looked for links on the way before that. Nothing goes behind the link, and one line
/// names it.
#[test]
fn nothing_goes_behind_a_link_that_came_on_the_way_right_before() {
    let mut wrong = Vec::new();
    for (output, moved, to, behind) in [
        ("out/d/x", "out/d", "../keep", &["keep/x"][..]),
        ("out/w/: x y", "out", "keep", &["keep/w/x", "keep/w/y"][..]),
    ] {
        let scratch = Scratch::new();
        behind.iter().for_each(|path| scratch.write(path, "the same"));
        let mut says = Says::new(&scratch);
        says.drive(&[("b", output)]);
        says.drive(&[("b", "far/b")]);
        fs::remove_file(scratch.path("far/b")).unwrap();
        let does = || {
            fs::rename(scratch.path(moved), scratch.path(&format!("{moved}.away"))).unwrap();
            symlink(to, scratch.path(moved)).unwrap();
        };
        says.before_put = Some(("b", &does));
        told();
        let ends = says.drive(&[("b", "far/b")]);
        let said = told();
        assert!(scratch.path(moved).is_symlink(), "UNKNOWN: {output}: the link did not come: {ends}");
        let there: Vec<Option<String>> = behind.iter().map(|path| text(&scratch.path(path))).collect();
        if there != vec![Some("the same".to_owned()); behind.len()] {
            wrong.push(format!(
                "{output}: behind the link {moved} -> {to}: {behind:?} are {there:?}; {ends}; said {said:?}"
            ));
        } else if said.len() != 1 || !said[0].contains(&format!("{moved} ")) {
            wrong.push(format!("{output}: no one line names the link {moved}: said {said:?}; {ends}"));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// An older result of `b` had the whole directory `out/w`, with the directory `s` in it. Now `s` is a link that a result of `a`
/// left, to a directory of somebody with the same file. The directory is not as `b` had it: all of it stays, and one line names the
/// link.
#[test]
fn a_directory_with_a_link_that_a_result_left_in_it_stays_with_a_line() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    scratch.write("keep/x", "the same");
    says.drive(&[("a", "far/a"), ("b", "out/w/: s/x y")]);
    fs::remove_dir_all(scratch.path("out/w/s")).unwrap();
    says.drive(&[("a", "out/w/s -> ../../keep"), ("b", "far/b")]);
    says.drive(&[("a", "far/a"), ("b", "far/b")]);
    fs::remove_file(scratch.path("far/b")).unwrap();
    told();
    let ends = says.drive(&[("a", "far/a"), ("b", "far/b")]);
    let said = told();
    let there = [text(&scratch.path("keep/x")), text(&scratch.path("out/w/y"))];
    assert_eq!(there, [Some("the same".to_owned()), Some("the same".to_owned())], "{ends}; said {said:?}");
    assert_eq!(said, ["out/w, which a result of b left, stays: out/w/s is a symbolic link to ../../keep"], "{ends}");
    assert_eq!(ends, "a kept, b restored");
}

/// A check changed `plan.txt` and was killed. Then somebody moved the file to a larger disk and left a link of his own in its place.
/// The next engine does not put back what the check changed: it would write over the link, or through it into a file that can be
/// another one now. The link stays, and so does the file behind it, and a line says why.
#[test]
fn what_a_killed_check_changed_is_not_put_back_over_a_link_of_somebody() {
    let scratch = Scratch::new();
    let (path, root) = (scratch.path("plan.txt"), scratch.path(""));
    let elsewhere = scratch.store_dir().with_file_name("plan.txt");
    scratch.store().keep_original(&path, b"level 1", b"level 2").unwrap();
    fs::write(&elsewhere, "level 2").unwrap();
    symlink(&elsewhere, &path).unwrap();
    let edited = scratch.store().put_back(&root).unwrap();
    assert_eq!(fs::read_link(&path).ok(), Some(elsewhere.clone()), "edited {edited:?}; at the path: {:?}", text(&path));
    assert_eq!(text(&elsewhere).as_deref(), Some("level 2"), "edited {edited:?}");
    assert!(edited.len() == 1 && edited[0].why.contains("symbolic link"), "edited {edited:?}");
}

/// A check changed `out/d/x` and was killed. That path leads through a link that a result left, to a file elsewhere. Nothing is
/// written through that link as the next engine puts back what the check changed.
#[test]
fn what_a_killed_check_changed_is_not_put_back_through_a_link_that_a_result_left() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let keep = scratch.store_dir().with_file_name("keep");
    fs::create_dir_all(&keep).unwrap();
    fs::write(keep.join("x"), "level 2").unwrap();
    says.drive(&[("a", "out/d -> ../../keep")]);
    says.drive(&[("a", "far/a")]);
    let path = scratch.path("out/d/x");
    assert_eq!(text(&path).as_deref(), Some("level 2"), "UNKNOWN: the link that `a` left leads elsewhere");
    scratch.store().keep_original(&path, b"level 1", b"level 2").unwrap();
    let edited = scratch.store().put_back(&scratch.path("")).unwrap();
    assert_eq!(text(&keep.join("x")).as_deref(), Some("level 2"), "edited {edited:?}");
    assert!(edited.len() == 1 && edited[0].why.contains("out/d on the way"), "edited {edited:?}");
}

/// The note of a killed engine names a half behind a link that a result left, and a file of somebody has that name there. A new
/// engine does not take it away through the link.
#[test]
fn a_half_of_a_killed_engine_is_not_taken_away_through_a_link_that_a_result_left() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let keep = scratch.store_dir().with_file_name("keep");
    fs::create_dir_all(&keep).unwrap();
    fs::write(keep.join(".x.incremental-1-1"), "somebody's").unwrap();
    says.drive(&[("a", "out/d -> ../../keep")]);
    says.drive(&[("a", "far/a")]);
    let half = scratch.path("out/d/.x.incremental-1-1");
    assert_eq!(text(&half).as_deref(), Some("somebody's"), "UNKNOWN: the link that `a` left leads elsewhere");
    fs::write(scratch.store().halves().join("note"), half.to_str().unwrap()).unwrap();
    told();
    let ends = says.drive(&[("a", "far/a")]);
    let said = told();
    assert_eq!(text(&keep.join(".x.incremental-1-1")).as_deref(), Some("somebody's"), "{ends}; said {said:?}");
}

/// The fault where `b` is put back, with one step more: nobody may write in the directory of somebody behind the link that `a`
/// left. To put `out/d/x` back there, the engine would make it writable through the link first. Neither may happen.
#[test]
fn a_directory_behind_a_link_that_a_result_left_is_not_made_writable() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root may write in any directory, so nothing is made writable
    }
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    left_behind_a_link(&scratch, &says);
    scratch.write("keep/x", "somebody's");
    let set = |mode| fs::set_permissions(scratch.path("keep"), fs::Permissions::from_mode(mode)).unwrap();
    set(0o555);
    let ends = says.drive(&[("a", "far/a"), ("b", "out/d/x")]);
    let mode = fs::metadata(scratch.path("keep")).unwrap().permissions().mode() & 0o777;
    set(0o755);
    assert!(!ends.contains("b ran"), "UNKNOWN: `b` ran, and its own run wrote: {ends}");
    let there = (format!("{mode:o}"), text(&scratch.path("keep/x")));
    assert_eq!(there, ("555".to_owned(), Some("somebody's".to_owned())), "{ends}");
}

/// The store is a link of somebody's to a directory elsewhere. It leads on: the records go there, a later run keeps by them, and
/// the link stays.
#[test]
fn a_store_that_is_a_link_of_somebody_leads_on() {
    let scratch = Scratch::new();
    let big = scratch.store_dir().with_file_name("big");
    fs::create_dir_all(&big).unwrap();
    symlink(&big, scratch.store_dir()).unwrap();
    let says = Says::new(&scratch);
    let ends = [says.drive(&[("b", "out/x")]), says.drive(&[("b", "out/x")])];
    assert_eq!(fs::read_link(scratch.store_dir()).ok(), Some(big.clone()), "{ends:?}");
    let records = fs::read_dir(big.join("records")).map(Iterator::count).unwrap_or(0);
    assert!(records > 0, "no records behind the link: {ends:?}");
    assert_eq!(ends, ["b ran", "b kept"]);
}

/// The marked plug-in reads `plan.txt` itself, and somebody has that as a link of his own to a file on a larger disk. The kit changes
/// no file behind a link: the link stays, the file behind it is as it was, and a line says that `plan.txt` was not checked.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn the_kit_leaves_a_link_of_somebody_to_the_file_that_the_plug_in_read() {
    let scratch = Scratch::new();
    let elsewhere = scratch.store_dir().with_file_name("plan.txt");
    fs::write(&elsewhere, "level 1").unwrap();
    symlink(&elsewhere, scratch.path("plan.txt")).unwrap();
    scratch.write("a.txt", "one");
    let mut engine = engine_program();
    engine.arg("check").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
    engine.args(["--beside", "10", "--watch", "--give", "HAND_OUT", "--accept", "plug-in"]).env("HAND_OUT", "1");
    engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin"), "one=read:a.txt"]);
    let done = engine.output().unwrap();
    let said = String::from_utf8_lossy(&done.stderr).into_owned();
    assert!(said.contains("plan.txt was not checked: "), "{said}");
    let at = scratch.path("plan.txt");
    let kind = fs::symlink_metadata(&at).map(|there| format!("{:?}", there.file_type()));
    assert_eq!(fs::read_link(&at).ok(), Some(elsewhere.clone()), "at plan.txt: {kind:?} {:?}; {said}", text(&at));
    assert_eq!(text(&elsewhere).as_deref(), Some("level 1"), "{said}");
}

/// A plug-in that reads `out/d/x` itself as it starts, outside its units. Its one unit `a` makes the link `out/d -> ../../keep`
/// where the file `turn` says 1, and `far/a` else.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
const PLUG_IN: &str = r#"import json, os, sys, time

def say(line):
    sys.stdout.write(json.dumps(line) + "\n")
    sys.stdout.flush()

def mark(word, unit):
    at = os.environ.get("INCREMENTAL_MARK")
    if at:
        os.path.exists(os.path.join(at, word, unit))

try:
    with open("out/d/x") as found:
        found.read()
except OSError:
    pass
say({"plugin": {"speaks": 3, "name": "links", "version": "1", "takes": 1, "places": {}}})
while True:
    line = sys.stdin.readline()
    if not line:
        break
    request = json.loads(line)
    questions = (request.get("answer") or {}).get("questions")
    if questions is not None:
        def answer(question):
            if "units" in question:
                return {"value": [{"unit": "a"}]}
            if "asks" in question:
                return {"value": {}}
            return "yes"
        say({"answers": [answer(one) for one in questions]})
        continue
    run = request.get("run") or {}
    for unit in run.get("units") or []:
        name = unit["unit"]
        mark("begin", name)
        with open("turn") as turn:
            first = turn.read().strip() == "1"
        if first:
            os.makedirs("out", exist_ok=True)
            if os.path.lexists("out/d"):
                os.remove("out/d")
            os.symlink("../../keep", "out/d")
            outputs = {"link": {"path": "out/d"}}
        else:
            os.makedirs("far", exist_ok=True)
            with open("far/a", "w") as made:
                made.write("the same")
            outputs = {"file": {"path": "far/a"}}
        time.sleep(0.1)
        mark("end", name)
        say({"ran": {"unit": name, "ended": "done", "outputs": outputs}})
    say({"done": run.get("id")})
"#;

/// An older result of `a` left the link `out/d`, to a directory of somebody outside the project, and the plug-in itself reads the
/// file `out/d/x` behind it. The kit changes no file behind a link: the file of somebody stays the very file that it was, and a line
/// says that `out/d/x` was not checked.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn the_kit_writes_nothing_through_a_link_that_a_result_left() {
    let scratch = Scratch::new();
    let keep = scratch.store_dir().with_file_name("keep");
    fs::create_dir_all(&keep).unwrap();
    fs::write(keep.join("x"), "somebody's").unwrap();
    let plugin = scratch.store_dir().with_file_name("plugin.py");
    fs::write(&plugin, PLUG_IN).unwrap();
    let engine = |command: &str| {
        let mut engine = engine_program();
        engine.arg(command).arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        if command == "check" {
            engine.args(["--beside", "10"]);
        }
        engine.args(["--watch", "--accept", "plug-in", "--", "python3", "-I"]).arg(&plugin);
        let done = engine.output().unwrap();
        let (out, errors) = (String::from_utf8_lossy(&done.stdout), String::from_utf8_lossy(&done.stderr));
        format!("{command}: {}\n{out}{errors}", done.status)
    };
    scratch.write("turn", "1");
    let first = engine("run");
    scratch.write("turn", "2");
    let second = engine("run");
    let is_left = scratch.path("out/d").is_symlink() && scratch.path("far/a").is_file();
    assert!(is_left, "UNKNOWN: the link that `a` left is not there:\n{first}\n{second}");
    let before = fs::metadata(keep.join("x")).unwrap().ino();
    let checked = engine("check");
    assert!(checked.contains("out/d/x was not checked: "), "{first}\n{second}\n{checked}");
    let after = fs::metadata(keep.join("x")).map(|there| there.ino()).ok();
    assert_eq!((text(&keep.join("x")), after), (Some("somebody's".to_owned()), Some(before)), "{checked}");
}

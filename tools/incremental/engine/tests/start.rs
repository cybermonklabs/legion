//! What a status says of a unit once the start of the run wrote what it writes before any unit, the host's restores and
//! removals: what the run then finds. Nothing of it gets into what a later run reads.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{Now, status_from};
use incremental::foreseen::{START, StartPut};
use incremental::message::{Asked, Question};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::PathBuf;

/// A file of the host's cache, outside the project, with this text.
fn object(scratch: &Scratch, name: &str, text: &str) -> PathBuf {
    let path = scratch.path("").parent().unwrap().join("cache").join(name);
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(&path, text).unwrap();
    path
}

/// What a status says of each unit, after these writes of the start.
fn now_after(scratch: &Scratch, plugin: &mut Closures, start: Vec<(PathBuf, StartPut)>) -> BTreeMap<String, Now> {
    status_from(&mut scratch.engine(plugin), &[], start, Vec::new()).unwrap()
}

/// `use` reads what the question asks, and writes `out.txt`.
fn reader(scratch: &Scratch, question: Question) -> Closures<'_> {
    let run = move |name: &str| {
        scratch.write("out.txt", "made");
        with_path(done(name, vec![Asked::Alone(question.clone())]), "text", "out.txt")
    };
    Closures::new(vec![unit("use")], |_, asked| yes(asked), run)
}

/// `in.txt` is set to `there`, or removed, after `use` read "one" there; a status hears that the start puts a copy of a file
/// of "one" there; the status then keeps the digests of what it read, as a host's status does; and the run after it, whose
/// start did not do that, finds `in.txt` as it is. Where what the status foresaw got into a record or into a kept digest,
/// that run would keep `use`.
fn after_a_start_that_did_not_happen(there: Option<&str>) {
    let scratch = Scratch::new();
    let mut plugin = reader(&scratch, file("in.txt"));
    scratch.write("in.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    let one = object(&scratch, "one", "one");
    match there {
        Some(text) => scratch.write("in.txt", text),
        None => fs::remove_file(scratch.path("in.txt")).unwrap(),
    }
    // Old enough that a digest of it is kept by its times: one that a status kept wrongly would then serve the run.
    before_a_load();
    let records = scratch.store().records("use").len();
    // The control: from the disk as it is, the unit runs.
    let said = now_after(&scratch, &mut plugin, Vec::new());
    assert!(matches!(said["use"], Now::Runs(_)), "{there:?}: {said:?}");
    // A copy that its owner may run has another content.
    let program = vec![(scratch.path("in.txt"), StartPut::File(one.clone(), true))];
    let said = now_after(&scratch, &mut plugin, program);
    assert!(matches!(said["use"], Now::Runs(_)), "{there:?}: {said:?}");
    let start = vec![(scratch.path("in.txt"), StartPut::File(one, false))];
    let mut engine = scratch.engine(&mut plugin);
    let said = status_from(&mut engine, &[], start, Vec::new()).unwrap();
    assert!(matches!(said["use"], Now::Holds(_)), "{there:?}: {said:?}");
    engine.keep_digests();
    drop(engine);
    assert_eq!(scratch.store().records("use").len(), records, "{there:?}: a status writes no record");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["use"], &file("in.txt")), "{there:?}: {ends:?}");
}

#[test]
fn a_unit_that_reads_a_file_that_the_start_puts_back_holds_and_a_run_without_that_start_finds_it_gone() {
    after_a_start_that_did_not_happen(None);
}

#[test]
fn a_unit_that_reads_a_file_that_the_start_puts_back_holds_and_a_run_without_that_start_finds_the_other_bytes() {
    after_a_start_that_did_not_happen(Some("other"));
}

#[test]
fn a_unit_that_reads_a_file_that_the_start_puts_back_as_a_link_holds_by_what_the_link_leads_to() {
    let scratch = Scratch::new();
    let mut plugin = reader(&scratch, file("in.txt"));
    scratch.write("in.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);
    let one = object(&scratch, "one", "one");
    let other = object(&scratch, "other", "other");
    fs::remove_file(scratch.path("in.txt")).unwrap();
    let link =
        |to: &PathBuf| vec![(scratch.path("in.txt"), StartPut::Link(to.as_os_str().as_encoded_bytes().to_vec()))];
    let said = now_after(&scratch, &mut plugin, link(&one));
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
    let said = now_after(&scratch, &mut plugin, link(&other));
    assert!(matches!(said["use"], Now::Runs(_)), "{said:?}");
    let nowhere = scratch.path("").parent().unwrap().join("cache").join("nowhere");
    let said = now_after(&scratch, &mut plugin, link(&nowhere));
    assert!(matches!(said["use"], Now::Runs(_)), "a link that leads nowhere: {said:?}");
}

#[test]
fn a_unit_that_reads_a_directory_holds_where_the_start_removes_what_came_into_it_and_only_there() {
    for question in [Question::Dir("d".to_owned()), Question::Tree("d".to_owned())] {
        let scratch = Scratch::new();
        let mut plugin = reader(&scratch, question.clone());
        scratch.write("d/a.txt", "a");
        runs_then_keeps(&scratch, &mut plugin);
        // What an instance that no plan holds any more left there.
        scratch.write("d/old/x.txt", "x");
        let said = now_after(&scratch, &mut plugin, Vec::new());
        assert!(matches!(said["use"], Now::Runs(_)), "{question:?}: {said:?}");
        let said = now_after(&scratch, &mut plugin, vec![(scratch.path("d/old"), StartPut::Gone)]);
        assert!(matches!(said["use"], Now::Holds(_)), "{question:?}: {said:?}");
        // What it removes below the directory that came in takes that directory away for nobody.
        let said = now_after(&scratch, &mut plugin, vec![(scratch.path("d/old/x.txt"), StartPut::Gone)]);
        assert!(matches!(said["use"], Now::Runs(_)), "{question:?}: {said:?}");
        // What it removes elsewhere leaves the directory as it is.
        let said = now_after(&scratch, &mut plugin, vec![(scratch.path("e"), StartPut::Gone)]);
        assert!(matches!(said["use"], Now::Runs(_)), "{question:?}: {said:?}");
        assert_eq!(scratch.read("d/old/x.txt"), "x", "{question:?}: a status removes nothing");
    }
}

#[test]
fn a_unit_that_reads_a_directory_that_the_start_puts_back_holds_and_one_with_another_file_runs() {
    let scratch = Scratch::new();
    let mut plugin = reader(&scratch, Question::Tree("d".to_owned()));
    scratch.write("d/a.txt", "A");
    scratch.write("d/sub/b.txt", "B");
    runs_then_keeps(&scratch, &mut plugin);
    let (a, b) = (object(&scratch, "a", "A"), object(&scratch, "b", "B"));
    fs::remove_dir_all(scratch.path("d")).unwrap();
    let said = now_after(&scratch, &mut plugin, Vec::new());
    assert!(matches!(said["use"], Now::Runs(_)), "{said:?}");
    // The start makes `d/sub` on the way to the file that it puts there.
    let whole = vec![
        (scratch.path("d"), StartPut::Dir),
        (scratch.path("d/a.txt"), StartPut::File(a.clone(), false)),
        (scratch.path("d/sub/b.txt"), StartPut::File(b.clone(), false)),
    ];
    let said = now_after(&scratch, &mut plugin, whole);
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
    let swapped = vec![
        (scratch.path("d"), StartPut::Dir),
        (scratch.path("d/a.txt"), StartPut::File(b, false)),
        (scratch.path("d/sub/b.txt"), StartPut::File(a.clone(), false)),
    ];
    let said = now_after(&scratch, &mut plugin, swapped);
    assert!(matches!(said["use"], Now::Runs(_)), "{said:?}");
    // One file of it, into the directory that is there.
    scratch.write("d/sub/b.txt", "B");
    let said = now_after(&scratch, &mut plugin, vec![(scratch.path("d/a.txt"), StartPut::File(a, false))]);
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
}

/// The host answers its own questions from what the start writes: an answer of it that rests on such a place is told, and
/// the unit does not wait for the start.
#[test]
fn a_unit_whose_answer_of_the_host_rests_on_what_the_start_writes_does_not_wait_for_the_start() {
    let scratch = Scratch::new();
    let listing = own("listing", "d");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "listing" => layer("the same", &[Question::Tree("d".to_owned())]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write("out.txt", "made");
        with_path(done(name, vec![got(own("listing", "d"), "the same")]), "text", "out.txt")
    };
    let mut plugin = Closures::new(vec![unit("use")], answer, run);
    scratch.write("d/a.txt", "a");
    runs_then_keeps(&scratch, &mut plugin);
    let a = object(&scratch, "a", "a");
    let said = now_after(&scratch, &mut plugin, vec![(scratch.path("d/b.txt"), StartPut::File(a, false))]);
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
    assert!(plugin.times(&listing) > 0, "the host was asked");
    assert!(!matches!(&said["use"], Now::Waits(on) if on == START), "{said:?}");
}

/// The start sets the owner write bit of the directory that a unit's directory output is gone from, as the host's restore
/// of a file there does. A status told that bit says that the output is put back, as the run after that start puts it
/// back; without it, it says that the output can not be put there, as the run does then. The status sets no bit, and
/// nothing of that start stays for the next one.
#[test]
fn a_directory_output_is_put_back_where_the_start_makes_its_directory_writable() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root writes into any directory
    }
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/tree/a.txt", "a");
        with_path(done(name, Vec::new()), "tree", "out/tree")
    };
    let mut plugin = Closures::new(vec![unit("tree")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_dir_all(scratch.path("out/tree")).unwrap();
    let parent = scratch.path("out");
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o555)).unwrap();
    let records = scratch.store().records("tree").len();
    let without = now_after(&scratch, &mut plugin, Vec::new());
    let with = status_from(&mut scratch.engine(&mut plugin), &[], Vec::new(), vec![parent.clone()]).unwrap();
    let after = now_after(&scratch, &mut plugin, Vec::new());
    let mode = fs::metadata(&parent).unwrap().permissions().mode();
    fs::set_permissions(&parent, fs::Permissions::from_mode(0o755)).unwrap();
    assert!(matches!(without["tree"], Now::Unplaced(_)), "{without:?}");
    assert!(matches!(with["tree"], Now::Restores(..)), "{with:?}");
    assert!(matches!(after["tree"], Now::Unplaced(_)), "nothing of that start stays: {after:?}");
    assert_eq!(mode & 0o200, 0, "a status sets no bit");
    assert_eq!(scratch.store().records("tree").len(), records, "a status writes no record");
    assert!(!scratch.path("out/tree").exists(), "a status puts nothing back");
}

/// A unit rested on the right to write in `dir`, which the owner has taken away since. The start of the run sets the owner
/// write bit of `dir` again, as the host's restore or removal of a file there does: a status told that bit says that the
/// unit holds, as the run after that start finds, whether the start puts a file there, only removes one, or puts nothing
/// there that the status is told of (the host leaves out a restore whose bytes are not in its cache yet). Without the bit
/// it says that the unit runs, as the run does then. The status sets no bit, and nothing of that start stays.
#[test]
fn a_right_to_write_that_the_start_gives_holds_whatever_the_start_puts_there() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root writes into any directory
    }
    let scratch = Scratch::new();
    scratch.write("dir/old.txt", "old");
    let mut plugin = reader(&scratch, Question::May("dir".to_owned(), "write".to_owned()));
    runs_then_keeps(&scratch, &mut plugin);
    let dir = scratch.path("dir");
    fs::set_permissions(&dir, fs::Permissions::from_mode(0o555)).unwrap();
    let one = object(&scratch, "one", "one");
    let starts = [
        ("a file put there", vec![(scratch.path("dir/new.txt"), StartPut::File(one, false))]),
        ("a file removed there", vec![(scratch.path("dir/old.txt"), StartPut::Gone)]),
        ("nothing put there", Vec::new()),
    ];
    let without = now_after(&scratch, &mut plugin, Vec::new());
    let with: Vec<_> = starts
        .into_iter()
        .map(|(what, start)| {
            let said = status_from(&mut scratch.engine(&mut plugin), &[], start, vec![dir.clone()]).unwrap();
            (what, said)
        })
        .collect();
    let after = now_after(&scratch, &mut plugin, Vec::new());
    let mode = fs::metadata(&dir).unwrap().permissions().mode();
    fs::set_permissions(&dir, fs::Permissions::from_mode(0o755)).unwrap();
    assert!(matches!(without["use"], Now::Runs(_)), "{without:?}");
    for (what, said) in with {
        assert!(matches!(said["use"], Now::Holds(_)), "{what}: {said:?}");
    }
    assert!(matches!(after["use"], Now::Runs(_)), "nothing of that start stays: {after:?}");
    assert_eq!(mode & 0o200, 0, "a status sets no bit");
    assert!(scratch.path("dir/old.txt").exists(), "a status removes nothing");
}

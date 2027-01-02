//! Who names a directory as the store that is none, such as the project, loses nothing in it: the engine says so and ends. A
//! new or an empty directory becomes a store, and a store from before there was a mark goes on as it is.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::mark;
use incremental::store::{Store, key_in};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _, symlink};
use std::os::unix::process::ExitStatusExt as _;
use std::path::{Path, PathBuf};
use std::process::{Output, Stdio};
use std::sync::Barrier;
use std::time::{Duration, SystemTime};

/// Each thing below a directory, and the directory itself: its rights, its time of a write, and what is in it.
fn all(dir: &Path) -> BTreeMap<PathBuf, (u32, i64, i64, Vec<u8>)> {
    let mut all = BTreeMap::new();
    let mut open = vec![dir.to_owned()];
    while let Some(path) = open.pop() {
        let there = fs::symlink_metadata(&path).unwrap();
        let is = if there.is_dir() {
            open.extend(fs::read_dir(&path).unwrap().map(|entry| entry.unwrap().path()));
            Vec::new()
        } else {
            fs::read(&path).unwrap_or_default()
        };
        all.insert(path, (there.mode(), there.mtime(), there.mtime_nsec(), is));
    }
    all
}

/// Which of these went, came or changed.
fn changed(before: &BTreeMap<PathBuf, (u32, i64, i64, Vec<u8>)>, dir: &Path) -> Vec<String> {
    let now = all(dir);
    let name = |path: &PathBuf| path.strip_prefix(dir).unwrap().display().to_string();
    let went = before.keys().filter(|path| !now.contains_key(*path)).map(|path| format!("{} went", name(path)));
    let moved = now.iter().filter_map(|(path, is)| match before.get(path) {
        None => Some(format!("{} came", name(path))),
        Some(was) if was.3 != is.3 || was.0 != is.0 => Some(format!("{} changed", name(path))),
        Some(was) => (was != is).then(|| format!("{} was written to", name(path))),
    });
    went.chain(moved).collect()
}

/// Makes these files in a new directory, each older than what a collection leaves alone. A path that ends with `/` is a
/// directory.
fn person(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir(dir).unwrap();
    for (name, text) in files {
        let path = dir.join(name);
        if name.ends_with('/') {
            fs::create_dir_all(path).unwrap();
            continue;
        }
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(&path, text).unwrap();
        let old = SystemTime::now() - Duration::from_secs(90 * 24 * 60 * 60);
        fs::File::options().write(true).open(&path).unwrap().set_modified(old).unwrap();
    }
}

fn plug_in() -> [&'static str; 3] {
    ["--", program_at(env!("CARGO_BIN_EXE_marked-plugin")), "all=copy:in.txt"]
}

fn engine(words: &[&str], store: &Path, more: &[&str]) -> Output {
    let mut engine = engine_program();
    engine.args(words).arg("--store").arg(store).args(more).stdin(Stdio::null()).output().unwrap()
}

/// Runs the one unit of the project, and gives what is said of it.
fn run(scratch: &Scratch, store: &Path, more: &[&str]) -> String {
    let root = scratch.path("");
    let ran = engine(&["run", "--watch", "--root", root.to_str().unwrap()], store, &[more, &plug_in()].concat());
    let said = [&ran.stdout, &ran.stderr].map(|said| String::from_utf8_lossy(said).into_owned()).concat();
    assert!(ran.status.success(), "{said}");
    said
}

fn has_mark(store: &Path) -> bool {
    fs::read_to_string(store.join(mark::NAME)).is_ok_and(|text| text.starts_with("incremental store\n"))
}

#[test]
fn with_the_two_options_exchanged_no_command_touches_the_project() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    let (st, p) = (scratch.store_dir(), scratch.dir().join("p"));
    run(&scratch, &st, &[]);
    let root = ["--root", st.to_str().unwrap()];
    let plugged = [&root[..], &plug_in()].concat();
    let commands: [(&[&str], &[&str]); 8] = [
        (&["status"], &plugged),
        (&["run"], &plugged),
        (&["check"], &plugged),
        (&["host"], &root),
        (&["show"], &["u"]),
        (&["withdraw", "--off"], &[]),
        (&["collect"], &[]),
        (&["collect", "--drop-refused"], &[]),
    ];
    let mut wrong = Vec::new();
    for (command, more) in commands {
        let files = [
            ("originals/album1/photo.jpg", "a photo"),
            ("originals/album2/b.jpg", "another one"),
            ("key", "the key is below the mat\n"),
            ("layers", "onion, cream, onion\n"),
        ];
        person(&p, &files);
        let before = all(&p);
        let ended = engine(command, &p, more);
        let said = String::from_utf8_lossy(&ended.stderr);
        let changed = changed(&before, &p);
        let says_it = [p.to_str().unwrap(), "nothing in it was changed", "key, layers, originals", "new or an empty"];
        if !changed.is_empty() || ended.status.code() != Some(2) || !says_it.iter().all(|one| said.contains(one)) {
            wrong.push(format!("{command:?}: {}, {changed:?}, {said}", ended.status));
        }
        fs::remove_dir_all(&p).unwrap();
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

#[test]
fn a_collection_takes_nothing_out_of_a_directory_that_is_no_store() {
    let scratch = Scratch::new();
    let p = scratch.dir().join("p");
    person(&p, &[("records/notes.txt", "my notes"), ("objects/mine.bin", "mine")]);
    let before = all(&p);
    let ended = engine(&["collect", "--drop-refused"], &p, &[]);
    assert_eq!(changed(&before, &p), [""; 0]);
    let said = String::from_utf8_lossy(&ended.stderr);
    assert!(
        ended.status.code() == Some(2) && said.contains("It has objects/mine.bin, records/notes.txt, which"),
        "{said}"
    );
}

/// How a file of stamps begins.
const STAMPS: &str = "incremental stamps 5 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n";

/// A way to open a store, with its error.
type Way = fn(&Path) -> Option<String>;

/// Each of these is seen by itself, also where all else there could be a store's, and on each way into a store.
#[test]
fn one_thing_that_no_engine_wrote_is_enough() {
    let digest = "0123456789abcdef".repeat(4);
    let record: &str = &format!("records/{digest}");
    let in_capitals: &str = &format!("records/{}", digest.to_uppercase());
    let object: &str = &format!("objects/{digest}");
    let in_object: &str = &format!("{object}/a");
    let keeps: &str = &format!("keeps-{digest}");
    let cases: [(&[(&str, &str)], &str); 23] = [
        (&[("records/", ""), ("notes.txt", "")], "notes.txt"),
        (&[("records/2024.csv", "")], "records/2024.csv"),
        (&[(in_capitals, "")], in_capitals),
        (&[(record, ""), ("originals/album/photo.jpg", "")], "originals/album"),
        (&[("records/", ""), (in_object, "")], object),
        (&[("records/", ""), ("views/index.html", "")], "views/index.html"),
        (&[("records/", ""), ("layers/one", "")], "layers/one"),
        (&[("records/", ""), ("halves/one", "")], "halves/one"),
        (&[("records/", ""), ("sets/one", "")], "sets/one"),
        (&[("records/", ""), ("loads/one", "")], "loads/one"),
        (&[("records/", ""), ("scratch/1-2-draft", "")], "scratch/1-2-draft"),
        (&[("records/", ""), ("runs/1/log", "")], "runs/1"),
        (&[("records/", ""), ("key", "a text")], "key"),
        (&[("records/", ""), ("layers", "a text")], "layers"),
        (&[("records/", ""), ("layers", "incremental design notes")], "layers"),
        (&[("records/", ""), ("layers", "incremental layers of paint")], "layers"),
        (&[("records/", ""), ("layers", "incremental layers 1 is the format that my program uses\n")], "layers"),
        (&[("records/", ""), ("layers", STAMPS)], "layers"),
        (&[("records/", ""), ("left", "a text")], "left"),
        (&[("records/", ""), (keeps, "a text")], keeps),
        (&[("records/", ""), (mark::NAME, "a text")], mark::NAME),
        // Each engine made `records` first.
        (&[("cache/a", "")], "cache"),
        (&[("objects/", "")], "objects"),
    ];
    let ways: [(&str, Way); 6] = [
        ("open", |dir| Store::open(dir).err().map(|error| error.to_string())),
        ("open_to_run", |dir| Store::open_to_run(dir).err().map(|error| error.to_string())),
        ("open_there", |dir| Store::open_there(dir).err().map(|error| error.to_string())),
        ("open_for_look", |dir| Store::open_for_look(dir).err().map(|error| error.to_string())),
        ("open_to_show", |dir| Store::open_to_show(dir).err().map(|error| error.to_string())),
        ("key_in", |dir| key_in(dir).err().map(|error| error.to_string())),
    ];
    let scratch = Scratch::new();
    let p = scratch.dir().join("p");
    for (files, named) in cases {
        person(&p, files);
        let before = all(&p);
        for (way, opens) in ways {
            let said = opens(&p).unwrap_or_else(|| panic!("{way} takes a directory with {named} for a store"));
            assert!(said.contains(&format!("It has {named}, which no engine wrote")), "{way}, {named}: {said}");
            assert_eq!(changed(&before, &p), [""; 0], "{way}, {named}");
        }
        fs::remove_dir_all(&p).unwrap();
    }
}

/// The engine writes the rest of a mark that another engine began. Through a link, or where the mark is another name of it, it
/// would write into a file of a person.
#[test]
fn a_link_in_the_place_of_the_mark_is_not_written_through() {
    let scratch = Scratch::new();
    let (p, file) = (scratch.dir().join("p"), scratch.dir().join("mine.txt"));
    for text in ["", "incre", "incremental store\n"] {
        fs::create_dir(&p).unwrap();
        fs::write(&file, text).unwrap();
        symlink(&file, p.join(mark::NAME)).unwrap();
        let ended = engine(&["collect"], &p, &[]);
        let said = String::from_utf8_lossy(&ended.stderr);
        assert_eq!(fs::read_to_string(&file).unwrap(), text, "{said}");
        assert!(ended.status.code() == Some(2) && said.contains("It has incremental-store, which"), "{text:?}: {said}");
        fs::remove_dir_all(&p).unwrap();
    }
    for text in ["", "incre"] {
        fs::create_dir(&p).unwrap();
        fs::write(&file, text).unwrap();
        fs::hard_link(&file, p.join(mark::NAME)).unwrap();
        let ended = engine(&["collect"], &p, &[]);
        let said = String::from_utf8_lossy(&ended.stderr);
        assert_eq!(fs::read_to_string(&file).unwrap(), text, "{said}");
        assert!(ended.status.code() == Some(2) && said.contains("It has incremental-store, which"), "{text:?}: {said}");
        fs::remove_dir_all(&p).unwrap();
    }
    // A whole mark is only read: who copies a store by hard links has a store.
    let (store, copy) = (scratch.store_dir(), scratch.dir().join("copy"));
    scratch.write("in.txt", "one");
    assert!(run(&scratch, &store, &[]).contains("ran"));
    fs::create_dir(&copy).unwrap();
    fs::hard_link(store.join(mark::NAME), copy.join(mark::NAME)).unwrap();
    assert!(mark::is_there(&copy).unwrap());
}

#[test]
fn the_error_says_the_first_names_and_how_many_more() {
    let scratch = Scratch::new();
    let p = scratch.dir().join("p");
    person(&p, &[("d", ""), ("b", ""), ("a", ""), ("e", ""), ("c", "")]);
    let said = Store::open(&p).err().unwrap().to_string();
    assert!(said.contains("It has a, b, c and 2 more, which"), "{said}");
}

#[test]
fn a_new_and_an_empty_directory_become_a_store() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    let (new, empty, linked) =
        (scratch.dir().join("new/store"), scratch.dir().join("empty"), scratch.dir().join("linked"));
    fs::create_dir(&empty).unwrap();
    // Somebody laid a part of the store on another disk before the first run.
    fs::create_dir(&linked).unwrap();
    fs::create_dir(scratch.dir().join("disk")).unwrap();
    symlink(scratch.dir().join("disk"), linked.join("objects")).unwrap();
    for store in [&new, &empty, &linked] {
        assert!(run(&scratch, store, &[]).contains("ran"), "{}", store.display());
        assert!(has_mark(store), "{}", store.display());
        assert!(run(&scratch, store, &[]).contains("kept"), "{}", store.display());
    }
    assert!(!names(&scratch.dir().join("disk")).is_empty());
}

#[test]
fn who_shows_records_writes_nothing() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    let store = scratch.store_dir();
    let show_of = |units: &[&str]| {
        let shown = engine(&["show"], &store, units);
        assert!(shown.status.success(), "{}", String::from_utf8_lossy(&shown.stderr));
        (String::from_utf8(shown.stdout).unwrap(), String::from_utf8(shown.stderr).unwrap())
    };
    let show = || show_of(&["all"]).0;
    let (shown, said) = show_of(&["all"]);
    assert!(shown.is_empty() && said.contains("no record of all"), "{shown}{said}");
    assert!(!store.exists(), "nobody ran anything there");
    run(&scratch, &store, &[]);
    fs::remove_file(store.join(mark::NAME)).unwrap();
    fs::remove_dir_all(store.join("layers")).unwrap();
    let before = all(&store);
    assert!(show().contains(r#""unit":"all""#));
    let (shown, said) = show_of(&["all", "nobody"]);
    assert!(shown.contains(r#""unit":"all""#) && said.contains("no record of nobody"), "{shown}{said}");
    assert!(!said.contains("no record of all"), "{said}");
    assert_eq!(changed(&before, &store), [""; 0]);
}

#[test]
fn a_store_from_before_the_mark_keeps_its_units() {
    let digest = "0123456789abcdef".repeat(4);
    // The engine makes no key where somebody gives one.
    for has_key in [true, false] {
        let scratch = Scratch::new();
        scratch.write("in.txt", "one");
        scratch.write("the key", &"k".repeat(32));
        let (store, key) = (scratch.store_dir(), scratch.path("the key"));
        let more = if has_key { Vec::new() } else { vec!["--key", key.to_str().unwrap()] };
        assert!(run(&scratch, &store, &more).contains("ran"));
        assert_eq!(store.join("key").exists(), has_key);
        fs::remove_file(store.join(mark::NAME)).unwrap();
        // What a run does not always leave, and what only older engines left.
        for part in ["damaged", "runs", "sets", "loads", "cache", "elsewhere"] {
            fs::create_dir(store.join(part)).unwrap();
        }
        for (name, text) in [
            (format!("damaged/{digest}-1767312000000"), "a text"),
            ("runs/2".to_owned(), ""),
            (format!("sets/{digest}"), "incremental sets 1"),
            (format!("loads/{digest}"), "incremental loads 1"),
            (format!("halves/{digest}"), ""),
            ("scratch/12-1767312000000000000-3".to_owned(), "half"),
            ("scratch/.incremental-map-12-3".to_owned(), "a"),
            ("withdrawals/1".to_owned(), r#"{"record":{"id":"another","why":"a test"}}"#),
            ("cache/anything".to_owned(), "a text"),
            ("elsewhere/anything".to_owned(), "a text"),
            (format!("keeps-{digest}"), &*format!("incremental keeps 1 {digest}\n")),
            (format!("refused-{digest}"), &*format!("incremental refused 1 {digest}\n")),
            (format!("differs-{digest}"), ""),
        ] {
            fs::write(store.join(name), text).unwrap();
        }
        // The first engine had its layers in a file.
        fs::remove_dir_all(store.join("layers")).unwrap();
        fs::write(store.join("layers"), format!("incremental layers 1 {digest}\n")).unwrap();
        let said = run(&scratch, &store, &more);
        assert!(said.contains("kept"), "with a key of its own: {has_key}: {said}");
        assert!(has_mark(&store));
    }
}

/// What the version before wrote, as it lies there: `stores/7-host` has no key and no mark.
#[test]
fn a_store_of_the_version_before_is_opened_with_its_records() {
    let scratch = Scratch::new();
    let from = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/stores/7-host");
    copy(&from, &scratch.store_dir());
    assert!(!has_mark(&scratch.store_dir()));
    let store = scratch.store();
    assert_eq!((store.records("name").len(), store.refused.len()), (1, 0));
    assert!(has_mark(&scratch.store_dir()));
    assert_eq!(names(&scratch.store_dir().join("records")), names(&from.join("records")));
}

/// A store that may only be read serves without the mark. Who may write everywhere makes it here.
#[test]
fn a_store_from_before_the_mark_serves_where_nothing_can_be_written() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    let store = scratch.store_dir();
    run(&scratch, &store, &[]);
    fs::remove_file(store.join(mark::NAME)).unwrap();
    fs::set_permissions(&store, fs::Permissions::from_mode(0o555)).unwrap();
    let opened = Store::open(&store).map(|store| store.records("all").len());
    fs::set_permissions(&store, fs::Permissions::from_mode(0o755)).unwrap();
    assert_eq!(opened.map_err(|error| error.to_string()), Ok(1));
}

#[test]
fn engines_that_open_a_new_store_at_once_all_open_it() {
    const ENGINES: usize = 8;
    let scratch = Scratch::new();
    for round in 0..400 {
        let store = scratch.dir().join(format!("store-{round}"));
        if round % 2 == 0 {
            fs::create_dir(&store).unwrap();
        }
        let begin = Barrier::new(ENGINES);
        let failed: Vec<String> = std::thread::scope(|scope| {
            let open = || {
                begin.wait();
                Store::open(&store).err().map(|error| error.to_string())
            };
            let all: Vec<_> = (0..ENGINES).map(|_| scope.spawn(open)).collect();
            all.into_iter().filter_map(|one| one.join().unwrap()).collect()
        });
        assert_eq!(failed, [""; 0], "round {round}");
        assert!(has_mark(&store), "round {round}");
    }
}

/// The system kills this engine at the first byte that it writes: that is the mark.
#[test]
fn what_an_engine_leaves_that_is_killed_as_it_makes_the_mark_becomes_a_store() {
    let scratch = Scratch::new();
    scratch.write("in.txt", "one");
    let store = scratch.store_dir();
    let mut shell = program("/bin/sh");
    shell.args([
        "-c",
        "ulimit -c 0; ulimit -f 0; exec \"$0\" \"$@\"",
        program_at(env!("CARGO_BIN_EXE_incremental-engine")),
    ]);
    let killed = shell.args(["withdraw", "--on", "--store"]).arg(&store).output().unwrap();
    assert_eq!(killed.status.signal(), Some(libc::SIGXFSZ), "{}", String::from_utf8_lossy(&killed.stderr));
    assert_eq!(names(&store), [mark::NAME]);
    assert!(!has_mark(&store));
    assert!(run(&scratch, &store, &[]).contains("ran"));
    assert!(has_mark(&store));
}

/// Each state that an engine can leave that is killed as it makes a store: a part of the mark, and then some directories. One
/// from before the mark left the directories alone.
#[test]
fn what_a_killed_engine_leaves_of_a_new_store_becomes_a_store() {
    let scratch = Scratch::new();
    let made = scratch.store_dir();
    drop(scratch.store());
    let text = fs::read(made.join(mark::NAME)).unwrap();
    let parts = ["records", "objects", "views", "withdrawals", "scratch", "halves", "originals", "layers"];
    let mut states: Vec<(Option<usize>, usize)> = (0..=text.len()).map(|bytes| (Some(bytes), 0)).collect();
    states.extend((0..=parts.len()).flat_map(|count| [(Some(text.len()), count), (None, count)]));
    for (number, (bytes, count)) in states.into_iter().enumerate() {
        let store = scratch.dir().join(number.to_string());
        fs::create_dir(&store).unwrap();
        if let Some(bytes) = bytes {
            fs::write(store.join(mark::NAME), &text[..bytes]).unwrap();
        }
        parts[..count].iter().for_each(|part| fs::create_dir(store.join(part)).unwrap());
        let state = format!("{bytes:?} bytes of the mark and {count} directories");
        Store::open(&store).unwrap_or_else(|error| panic!("{state}: {error}"));
        assert_eq!(names(&store), names(&made), "{state}");
        assert!(has_mark(&store), "{state}");
    }
}

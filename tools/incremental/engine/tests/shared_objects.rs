//! A host that keeps a copy of each output of its own, in its cache say, names that copy with the output
//! ([`incremental::message::Ran::copies`]). The store keeps that file itself as its object, in place of a copy of its own,
//! where it is no link, nobody may write it, it is this user's on the file system of the store, and the engine finds the same
//! bytes in it. Else the store copies the output, as it does where the host names nothing. An object that somebody wrote to
//! through another name is never put back: its unit runs, and one line names the object. And a file that has several links
//! and that nobody may write is not read again in a later run where only another link of it went.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question, Why};
use incremental::store::LOOKED_AT;
use incremental::world::{digest, files_read};
use serde_json::json;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// The notes that the engine said, in all tests of this file.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

fn told(text: &str) {
    TOLD.lock().unwrap().push(text.to_owned());
}

/// The files that this process read are one list, and asking empties it: the tests that count reads take this first.
static READS: Mutex<()> = Mutex::new(());

/// The device and inode of the file at this path.
fn number(path: &Path) -> (u64, u64) {
    let there = fs::metadata(path).unwrap();
    (there.dev(), there.ino())
}

/// Where the store keeps the object of these bytes.
fn object(scratch: &Scratch, bytes: &[u8]) -> PathBuf {
    scratch.store_dir().join("objects").join(digest(bytes))
}

/// The host's copy, beside the project and the store.
fn copy_of(scratch: &Scratch) -> PathBuf {
    scratch.store_dir().with_file_name("cache").join("out")
}

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// `u` makes `out.txt` with `bytes`, and the host names `copy` as its copy of it, which it makes anew with `copy_has`, as
/// `mode` says.
fn maker<'a>(scratch: &'a Scratch, bytes: &'a [u8], copy_has: &'a [u8], mode: u32) -> Closures<'a> {
    let run = move |name: &str| {
        fs::write(scratch.path("out.txt"), bytes).unwrap();
        let copy = copy_of(scratch);
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        let _ = fs::remove_file(&copy);
        fs::write(&copy, copy_has).unwrap();
        set_mode(&copy, mode);
        let mut ran = with_path(done(name, Vec::new()), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy);
        ran
    };
    Closures::new(vec![unit("u")], |_, asked| yes(asked), run)
}

#[test]
fn the_copy_of_the_host_is_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(number(&object(&scratch, b"made")), number(&copy_of(&scratch)));
    assert_eq!(fs::read(copy_of(&scratch)).unwrap(), b"made");
}

/// The control for the test before: a copy with other bytes of the same size is not taken, and stays as it is.
#[test]
fn a_copy_with_other_bytes_is_not_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"mad3", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    let object = object(&scratch, b"made");
    assert_ne!(number(&object), number(&copy_of(&scratch)));
    assert_eq!(fs::read(object).unwrap(), b"made");
    assert_eq!(fs::read(copy_of(&scratch)).unwrap(), b"mad3");
}

/// On an overlay, as a container's root file system often is, a file has the device of the layer that holds it, and a
/// directory that of the overlay: the store compares the copy's device with that of a file of its own, and keeps the copy
/// there too. The store and the copy are in `/tmp` here, which is such an overlay in the build's Jobs. Where `/tmp` is no
/// overlay, this is the first test of this file again, and it says so.
#[test]
fn the_copy_of_the_host_is_the_object_on_an_overlay_too() {
    let scratch = Scratch::in_dir(Path::new("/tmp"));
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    let directory = fs::metadata(scratch.store_dir().join("objects")).unwrap().dev();
    let devices = if directory == number(&copy_of(&scratch)).0 { "the same device" } else { "two devices: an overlay" };
    eprintln!("/tmp: the directory objects/ and the copy have {devices}");
    assert_eq!(number(&object(&scratch, b"made")), number(&copy_of(&scratch)));
}

/// Its owner could write the object through that name in place, with no time that the engine can see moving later.
#[test]
fn a_copy_that_may_be_written_is_not_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o644);
    runs_then_keeps(&scratch, &mut plugin);
    assert_ne!(number(&object(&scratch, b"made")), number(&copy_of(&scratch)));
}

/// A tool has the host's copy open for writing and mapped, from before the store opened it, and changes it through the map
/// while the store takes it in, in a part that the store compared already. A change through a map moves none of the file's
/// times, so its stamp is the same before and after. The store may still keep the copy as its object, but it never takes it
/// as checked ([`incremental::world::Beside::Same::named`]): that needs a lease for reading from the open to the name, which
/// nobody gets while somebody has the file open for writing. So the first use reads it.
#[test]
fn a_copy_that_a_tool_changes_through_a_map_while_the_store_takes_it_in_is_not_taken_as_checked() {
    const PART: usize = 1 << 17;
    let scratch = Scratch::in_memory();
    let bytes: Vec<u8> = (0..3 * PART).map(|at| u8::try_from(at % 251).unwrap()).collect();
    let out = scratch.path("out.txt");
    fs::write(&out, &bytes).unwrap();
    let copy = copy_of(&scratch);
    fs::create_dir_all(copy.parent().unwrap()).unwrap();
    fs::write(&copy, &bytes).unwrap();
    let tool = fs::File::options().read(true).write(true).open(&copy).unwrap();
    let rights = libc::PROT_READ | libc::PROT_WRITE;
    let fd = std::os::fd::AsRawFd::as_raw_fd(&tool);
    let map = unsafe { libc::mmap(std::ptr::null_mut(), PAGE, rights, libc::MAP_SHARED, fd, 0) };
    assert_ne!(map, libc::MAP_FAILED);
    let at = map as usize;
    let put = move |byte: u8| unsafe { (at as *mut u8).write_volatile(byte) };
    // The first write through the map moves the times, as it makes the page writable: before the store looks.
    put(bytes[0]);
    set_mode(&copy, 0o444);
    let times = |path: &Path| {
        let there = fs::metadata(path).unwrap();
        (there.mtime(), there.mtime_nsec(), there.ctime(), there.ctime_nsec(), there.len())
    };
    let before = times(&copy);
    let objects = scratch.store_dir().join("objects");
    fs::create_dir_all(&objects).unwrap();
    let parts = AtomicUsize::new(0);
    let mut see = |_: &[u8]| {
        // The second part: the first one was compared, and the change lands in it.
        if parts.fetch_add(1, Ordering::Relaxed) == 1 {
            put(bytes[0] ^ 1);
        }
    };
    let device = fs::metadata(&copy).unwrap().dev();
    let name = scratch.store_dir().join("name");
    let (found, _) = incremental::world::take_in_beside(&out, &copy, &objects, device, &name, true, &mut see).unwrap();
    assert!(parts.load(Ordering::Relaxed) >= 2, "the tool changed nothing: no scene");
    assert_eq!(fs::read(&copy).unwrap()[0], bytes[0] ^ 1, "the change is in the copy");
    let after = times(&copy);
    assert_eq!((after.0, after.1, after.4), (before.0, before.1, before.4), "the change moved a time: no scene");
    match found {
        incremental::world::Beside::Same { digest: taken, named, .. } => {
            assert_eq!(taken, digest(&bytes));
            assert!(named.is_none(), "taken as checked, with other bytes than its digest");
        }
        incremental::world::Beside::Other => {}
        incremental::world::Beside::Not => panic!("the copy was not taken in at all: no scene"),
    }
    unsafe { libc::munmap(map, PAGE) };
    drop(tool);
}

/// A run gives a host's file a name in `scratch` and then in `objects` long after the host wrote it, and names it in a record
/// only later: a collection meanwhile takes its age from that name. A file with one name goes by when it was written.
#[test]
fn a_file_of_the_host_is_as_old_as_its_newest_name_in_the_store() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    let store = scratch.store_dir();
    let cache = store.with_file_name("cache");
    let long_ago = SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60);
    for name in ["shared", "alone"] {
        fs::write(cache.join(name), name).unwrap();
        fs::File::options().write(true).open(cache.join(name)).unwrap().set_modified(long_ago).unwrap();
    }
    fs::hard_link(cache.join("shared"), store.join("scratch").join("shared")).unwrap();
    fs::hard_link(cache.join("shared"), object(&scratch, b"shared")).unwrap();
    // The control: a file of the store's own, as old, with one name.
    fs::rename(cache.join("alone"), object(&scratch, b"alone")).unwrap();
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
    assert!(store.join("scratch").join("shared").exists());
    assert!(object(&scratch, b"shared").exists());
    assert!(!object(&scratch, b"alone").exists(), "the control");
    assert!(object(&scratch, b"made").exists(), "a record names it");
}

/// A later run whose output has the same bytes finds the copy as the object already: that file's time of a change moves, as a
/// new name's would, so that a collection takes its age from this run, which names it in a record only at its end.
#[test]
fn a_copy_that_is_the_object_already_is_named_anew() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let copy = copy_of(&scratch);
    let run = |name: &str| {
        fs::write(scratch.path("out.txt"), b"made").unwrap();
        if !copy.exists() {
            fs::create_dir_all(copy.parent().unwrap()).unwrap();
            fs::write(&copy, b"made").unwrap();
            set_mode(&copy, 0o444);
        }
        let mut ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy.clone());
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let object = object(&scratch, b"made");
    assert_eq!(number(&object), number(&copy));
    let changed = || fs::metadata(&object).map(|there| (there.ctime(), there.ctime_nsec())).unwrap();
    let before = changed();
    sleep(Duration::from_millis(50));
    scratch.write("in", "2");
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    assert_eq!(number(&object), number(&copy));
    assert_ne!(changed(), before);
}

/// `u` makes `out.txt` as a host that checks its outputs out by hard links does: its copy first, which nobody may write,
/// and the output as another name of it, so that the run ends with the output and its copy as one file.
fn checked_out_by_link(scratch: &Scratch) -> Closures<'_> {
    let run = move |name: &str| {
        let copy = copy_of(scratch);
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        let _ = fs::remove_file(&copy);
        let _ = fs::remove_file(scratch.path("out.txt"));
        fs::write(&copy, b"made").unwrap();
        set_mode(&copy, 0o444);
        fs::hard_link(&copy, scratch.path("out.txt")).unwrap();
        let mut ran = with_path(done(name, Vec::new()), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy);
        ran
    };
    Closures::new(vec![unit("u")], |_, asked| yes(asked), run)
}

/// The store keeps the copy as its object after the line, by a name of its own, which moves the output's time of a change:
/// that is no change of the output, and the next run keeps the result.
#[test]
fn an_output_that_is_the_copy_of_the_host_is_kept() {
    let scratch = Scratch::new();
    let mut plugin = checked_out_by_link(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(number(&object(&scratch, b"made")), number(&scratch.path("out.txt")));
}

/// The output is the copy itself: the store reads its bytes once for their digest, and does not read the copy beside, which
/// is the same file.
#[test]
fn an_output_that_is_the_copy_itself_is_read_once() {
    let _alone = READS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = checked_out_by_link(&scratch);
    files_read();
    let ends = scratch.drive(&mut plugin);
    let read = files_read();
    assert_eq!(ends["u"], End::Ran(Why::NoRecord, None));
    let count = |path: PathBuf| read.iter().filter(|one| **one == path).count();
    assert_eq!((count(scratch.path("out.txt")), count(copy_of(&scratch))), (1, 0), "{read:?}");
}

/// The units of the next two tests: `u` makes `out.txt` as the host does, a copy of the host's that nobody may write, as old as
/// a tick when `u` ends, so that only the store's name of it is new then. `v` reads it, as a plug-in that names the moment of
/// its read does: it asks for it before it runs and says when it read it. `edit` runs at the start of `v`, before its read.
fn read_after_the_store<'a>(
    scratch: &'a Scratch,
    edit: impl Fn(&Path) + 'a,
) -> (Closures<'a>, std::rc::Rc<std::cell::Cell<usize>>) {
    let reads = std::rc::Rc::new(std::cell::Cell::new(0));
    let count = reads.clone();
    let run = move |name: &str| {
        if name == "v" {
            edit(&scratch.path("out.txt"));
            let read = fs::read(scratch.path("out.txt")).unwrap();
            fs::write(scratch.path("v.txt"), &read).unwrap();
            count.set(count.get() + 1);
            let now = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap();
            let read = Asked::AsOf {
                question: file("out.txt"),
                as_of: u64::try_from(now.as_nanos()).unwrap(),
                wrote_there: false,
            };
            return with_path(done(name, vec![read]), "out", "v.txt");
        }
        let copy = copy_of(scratch);
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        let _ = fs::remove_file(&copy);
        let _ = fs::remove_file(scratch.path("out.txt"));
        fs::write(&copy, b"made").unwrap();
        set_mode(&copy, 0o444);
        fs::hard_link(&copy, scratch.path("out.txt")).unwrap();
        sleep(Duration::from_millis(50));
        let mut ran = with_path(done(name, Vec::new()), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy);
        ran
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "v" => value(json!({"asks": [file("out.txt")], "complete": true})),
        _ => yes(asked),
    };
    (Closures::new(vec![unit("u"), needs("v", &["u"])], answer, run), reads)
}

/// The store names `u`'s output after `u`'s line, which moves its time of a change. Where that falls in the tick of the
/// moment at which `v` was decided, nothing but the store's own look saw the file before that moment. That move is no change
/// of what `v` read, and the next run keeps both. How the two fall varies: about one try in three meets it, so this tries
/// twenty fresh projects.
#[test]
fn a_unit_that_reads_an_output_that_is_the_copy_of_the_host_is_kept() {
    for _ in 0..20 {
        let scratch = Scratch::new();
        let (mut plugin, _) = read_after_the_store(&scratch, |_| {});
        runs_then_keeps(&scratch, &mut plugin);
    }
}

/// Somebody writes other bytes of the same size into `u`'s output after the store named it and before `v` reads it: gives it
/// the right to write, writes, sets its time of a content change back and takes the right away. Its stamp then differs from
/// the one that the store read only in its time of a change, as the store's own name makes it, so the file is read once more.
/// `v` read the other bytes, so the next run runs it again, and its output has what `out.txt` has.
#[test]
fn a_reader_of_an_output_written_in_place_after_the_store_named_it_runs_again() {
    let scratch = Scratch::new();
    let wrote = std::cell::Cell::new(false);
    let edit = |out: &Path| {
        if wrote.replace(true) {
            return;
        }
        let modified = fs::metadata(out).unwrap().modified().unwrap();
        set_mode(out, 0o644);
        let mut file = fs::OpenOptions::new().write(true).truncate(true).open(out).unwrap();
        std::io::Write::write_all(&mut file, b"MADE").unwrap();
        file.set_modified(modified).unwrap();
        drop(file);
        set_mode(out, 0o444);
    };
    let (mut plugin, reads) = read_after_the_store(&scratch, edit);
    let first = scratch.drive(&mut plugin);
    assert!(first.values().all(|end| *end == End::Ran(Why::NoRecord, None)), "{first:?}");
    assert_eq!(fs::read(scratch.path("v.txt")).unwrap(), b"MADE");
    let second = scratch.drive(&mut plugin);
    assert_ne!(second["v"], KEPT, "{second:?}");
    assert_eq!(reads.get(), 2);
    assert_eq!(fs::read(scratch.path("v.txt")).unwrap(), fs::read(scratch.path("out.txt")).unwrap(), "{second:?}");
}

/// Another project shares the host's cache and makes and removes names of its files all the time, also between the line of
/// `u` and the store's look at its output, which is one of them: that too moves the output's time of a change alone. The
/// result is kept, and the next run reads the output once at most.
#[test]
fn an_output_that_another_project_names_meanwhile_is_kept() {
    let _alone = READS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = checked_out_by_link(&scratch);
    let (copy, other) = (copy_of(&scratch), copy_of(&scratch).with_file_name("other"));
    let (stop, names) = (AtomicBool::new(false), AtomicUsize::new(0));
    let (first, second, read) = std::thread::scope(|scope| {
        scope.spawn(|| {
            while !stop.load(Ordering::Relaxed) {
                if fs::hard_link(&copy, &other).is_ok() {
                    names.fetch_add(1, Ordering::Relaxed);
                    let _ = fs::remove_file(&other);
                }
            }
        });
        let first = scratch.drive(&mut plugin);
        files_read();
        let second = scratch.drive(&mut plugin);
        let read = files_read().into_iter().filter(|path| path.starts_with(scratch.path(""))).count();
        stop.store(true, Ordering::Relaxed);
        (first, second, read)
    });
    assert!(names.load(Ordering::Relaxed) > 0, "the other project made no name");
    assert_eq!(first["u"], End::Ran(Why::NoRecord, None));
    assert_eq!(second["u"], KEPT);
    assert!(read <= 1, "the output was read {read} times");
}

/// `u` makes `a.txt`, and its copy may be written; `v` makes `b.txt` with the same bytes after it, and its copy can be the
/// object. The object that `u` left, another file, goes for that one, as it would for one that the store makes.
#[test]
fn an_object_that_is_another_file_goes_for_the_copy() {
    let scratch = Scratch::new();
    let cache = scratch.store_dir().with_file_name("cache");
    let run = |name: &str| {
        let (path, mode) = if name == "u" { ("a.txt", 0o644) } else { ("b.txt", 0o444) };
        fs::write(scratch.path(path), b"made").unwrap();
        fs::create_dir_all(&cache).unwrap();
        fs::write(cache.join(name), b"made").unwrap();
        set_mode(&cache.join(name), mode);
        let mut ran = with_path(done(name, Vec::new()), "out", path);
        ran.copies.insert(scratch.path(path), cache.join(name));
        ran
    };
    let mut plugin = Closures::new(vec![unit("u"), needs("v", &["u"])], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == End::Ran(Why::NoRecord, None)), "{ends:?}");
    assert_eq!(number(&object(&scratch, b"made")), number(&cache.join("v")));
    assert_ne!(number(&cache.join("u")), number(&cache.join("v")));
}

/// Somebody writes to the copy, which is the object: that is not put back where the output is gone. The object goes to
/// `damaged/` in the store before anything is put back, with what was written, one line says so, the unit runs, and its run
/// makes a good object again.
#[test]
fn an_object_that_was_written_through_the_copy_is_not_put_back() {
    incremental::aside::tell_by(told);
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    scratch.drive(&mut plugin);
    let copy = copy_of(&scratch);
    set_mode(&copy, 0o644);
    fs::write(&copy, b"mad3").unwrap();
    set_mode(&copy, 0o444);
    fs::remove_file(scratch.path("out.txt")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(&ends["u"], End::Ran(Why::OutputLost(name), _) if name == "out"), "{ends:?}");
    let object = object(&scratch, b"made");
    let damaged: Vec<PathBuf> =
        fs::read_dir(scratch.store_dir().join("damaged")).unwrap().map(|entry| entry.unwrap().path()).collect();
    assert_eq!(damaged.len(), 1, "{damaged:?}");
    assert_eq!(fs::read(&damaged[0]).unwrap(), b"mad3");
    let line = incremental::store::damaged_line(&object, &damaged[0]);
    assert_eq!(TOLD.lock().unwrap().iter().filter(|one| **one == line).count(), 1, "{line}");
    assert_eq!(scratch.read("out.txt"), "made");
    assert_eq!(fs::read(&object).unwrap(), b"made");
}

/// A host that keeps its cache by the store's records asks the store for their files ([`incremental::store::Store::file`]).
/// One that this process checked and that was written since through the copy is checked again, and is not given.
#[test]
fn an_object_that_was_written_after_its_check_is_checked_again() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    scratch.drive(&mut plugin);
    let store = scratch.store();
    let named = || store.outputs_named("out").unwrap().into_iter().map(|(_, file)| file).collect::<Vec<_>>();
    assert_eq!(named(), [object(&scratch, b"made")]);
    let copy = copy_of(&scratch);
    set_mode(&copy, 0o644);
    fs::write(&copy, b"mad3").unwrap();
    set_mode(&copy, 0o444);
    assert_eq!(named(), Vec::<PathBuf>::new());
}

/// What a host that checks its outputs out by hard links does: each output can't be written, and another name of it is in
/// the host's cache. Once that one goes, the file's time of a change moves, and nothing else of it. That is no name of the
/// store's: who makes the file writable, writes it, and puts its times and its rights back moves no more. So each file is
/// read once, nothing starts, and the run after reads none again. Gives how long the run that read took.
fn links_go(count: usize, size: usize) -> Duration {
    let _alone = READS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let names: Vec<String> = (0..count).map(|number| format!("out{number}.bin")).collect();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        for (number, one) in names.iter().enumerate() {
            let mut bytes = vec![b'x'; size];
            bytes[..8].copy_from_slice(&(number as u64).to_le_bytes());
            fs::write(scratch.path(one), bytes).unwrap();
            ran = with_path(ran, one, one);
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let cache = scratch.store_dir().with_file_name("cache");
    fs::create_dir_all(&cache).unwrap();
    for one in &names {
        set_mode(&scratch.path(one), 0o444);
        fs::hard_link(scratch.path(one), cache.join(one)).unwrap();
    }
    // A read is kept only of a file that changed a while before.
    sleep(Duration::from_millis(60));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    for one in &names {
        fs::remove_file(cache.join(one)).unwrap();
    }
    sleep(Duration::from_millis(60));
    let project = |read: Vec<PathBuf>| read.into_iter().filter(|path| path.starts_with(scratch.path(""))).count();
    files_read();
    let began = Instant::now();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let took = began.elapsed();
    assert_eq!(project(files_read()), count, "each file is read once");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(project(files_read()), 0, "and then not again");
    took
}

#[test]
fn a_file_is_read_once_where_another_link_of_it_went_and_then_not_again() {
    links_go(3, 1024);
}

/// The same with 300 files of 1 MiB. It says how long the run that read them took.
#[test]
#[ignore = "300 MiB: run it by name"]
fn three_hundred_files_of_a_mebibyte_are_read_once_where_another_link_of_each_went() {
    let took = links_go(300, 1 << 20);
    eprintln!("the run after the other links went took {} ms", took.as_millis());
}

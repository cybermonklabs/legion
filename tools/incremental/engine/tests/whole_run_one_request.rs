//! A whole run: two units of one asker, so in one request whose records the engine makes together (`Engine::finish`), rest
//! on the same file through two different questions: a tree and a file in it,
//! or a file by its path and by a link to its directory. Somebody writes the file between the engine's look and read for
//! the one and those for the other. Its own binary, since it takes the place of `open64` for the whole process.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question};
use std::ffi::{CStr, CString, c_char, c_int, c_uint};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The paths by which the file is opened, the path to write, the text to write into it, and how many opens by any of the paths
/// to let pass first.
struct Armed {
    paths: Vec<CString>,
    write: CString,
    text: &'static [u8],
    skip: usize,
    /// Write at the first open by another path than the first open's, and not by `skip`.
    second: bool,
    /// The path of the first open.
    first: Option<usize>,
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// Each open by one of the armed paths, in turn, and where the text was written.
static OPENS: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The tests share `ARMED`: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// Every `File::open` of this process comes here (the standard library calls `open64`). Where it opens one of the armed paths,
/// after `skip` such opens, the text is written into the file first, once, and the open goes on.
///
/// # Safety
///
/// As `open64`: `path` is a string that ends with a zero.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn open64(path: *const c_char, flags: c_int, mode: c_uint) -> c_int {
    // SAFETY: as `open64`, `path` is a string that ends with a zero.
    let asked = unsafe { CStr::from_ptr(path) };
    {
        let mut armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(one) = armed.as_mut()
            && let Some(by) = one.paths.iter().position(|path| path.as_c_str() == asked)
        {
            let mut opens = OPENS.lock().unwrap_or_else(PoisonError::into_inner);
            let first = *one.first.get_or_insert(by);
            let waits = if one.second { by == first } else { one.skip > 0 };
            if waits {
                one.skip = one.skip.saturating_sub(1);
                opens.push(format!("open by {by}"));
            } else {
                // SAFETY: a path that ends with a zero, and a buffer of that length.
                unsafe {
                    let flags = libc::O_WRONLY | libc::O_TRUNC | libc::O_CLOEXEC;
                    let fd = libc::syscall(libc::SYS_openat, libc::AT_FDCWD, one.write.as_ptr(), flags, 0);
                    let fd = c_int::try_from(fd).unwrap_or(-1);
                    assert!(fd >= 0, "the armed path can't be opened to write");
                    let wrote = libc::write(fd, one.text.as_ptr().cast(), one.text.len());
                    assert_eq!(usize::try_from(wrote).ok(), Some(one.text.len()));
                    libc::close(fd);
                }
                opens.push(format!("WRITTEN, then open by {by}"));
                *armed = None;
            }
        }
    }
    // SAFETY: the arguments of `open64`, as given.
    let fd = unsafe { libc::syscall(libc::SYS_openat, libc::AT_FDCWD, path, flags, mode) };
    c_int::try_from(fd).unwrap_or(-1)
}

fn c_path(scratch: &Scratch, path: &str) -> CString {
    CString::new(scratch.path(path).into_os_string().into_encoded_bytes()).unwrap()
}

/// One unit of a scene: its name, its question, and the path by which it reads the file.
type One = (&'static str, Question, &'static str);

/// What came of one scene.
struct Seen {
    skip: usize,
    opens: Vec<String>,
    fired: bool,
    first: String,
    second: String,
    kept: Vec<&'static str>,
}

/// `units` read the file `write` (each by its own path and question) and make `out/<unit>` of it, all in one request, so
/// that their ends come together. It says `1`. After the last run, and before the engine opened the file for the `skip`th
/// time since (by any of the units' paths), somebody writes `two` into it. Each unit made its output of `1`, so none may be
/// kept at the next run where the file says `two`.
fn scene(units: &[One], write: &str, put: impl Fn(&Scratch), skip: usize, second: bool) -> Seen {
    let scratch = Scratch::new();
    put(&scratch);
    scratch.write(write, "1");
    later();
    let left = std::cell::Cell::new(units.len());
    let armed_once = std::cell::Cell::new(false);
    let run = |name: &str| {
        let (_, asks, read) = units.iter().find(|one| one.0 == name).unwrap();
        let out = format!("out/{name}");
        scratch.write(&out, &scratch.read(read));
        // Armed once, as the last unit of the first run ends: the next run runs them again.
        left.set(left.get().saturating_sub(1));
        if left.get() == 0 && !armed_once.replace(true) {
            let paths = units.iter().map(|one| c_path(&scratch, one.2)).collect();
            OPENS.lock().unwrap_or_else(PoisonError::into_inner).clear();
            let armed = Armed { paths, write: c_path(&scratch, write), text: b"two", skip, second, first: None };
            *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = Some(armed);
        }
        with_path(done(name, vec![Asked::Alone(asks.clone())]), "text", &out)
    };
    let mut plugin = Closures::new(units.iter().map(|one| asker(one.0, "p")).collect(), |_, asked| yes(asked), run);
    let first = scratch.drive(&mut plugin);
    let opens = OPENS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let fired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_none();
    let made: Vec<String> = units.iter().map(|one| scratch.read(&format!("out/{}", one.0))).collect();
    assert!(made.iter().all(|one| one == "1"), "skip {skip}: {made:?} {first:?}");
    later();
    let second = scratch.drive(&mut plugin);
    let kept = if fired && scratch.read(write) == "two" {
        units.iter().map(|one| one.0).filter(|name| !matches!(second[*name], End::Ran(..))).collect()
    } else {
        Vec::new()
    };
    Seen { skip, opens, fired, first: format!("{first:?}"), second: format!("{second:?}"), kept }
}

/// Each `skip` from 0 until one where the write never came, with the units in both orders: no unit may be kept.
fn no_unit_kept(units: &[One], write: &str, put: impl Fn(&Scratch)) {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let mut seen = Vec::new();
    let mut fired = 0;
    for order in [units.to_vec(), units.iter().rev().cloned().collect()] {
        for skip in 0..12 {
            let one = scene(&order, write, &put, skip, false);
            let is_fired = one.fired;
            fired += usize::from(is_fired);
            seen.push((order.iter().map(|one| one.0).collect::<Vec<_>>(), one));
            if !is_fired {
                break;
            }
        }
    }
    assert!(fired > 0, "UNKNOWN: the engine never opened {write} after the runs");
    let wrong: Vec<String> = seen
        .iter()
        .filter(|(_, one)| !one.kept.is_empty())
        .map(|(order, one)| {
            format!(
                "order {order:?} skip {}: kept {:?}, opens {:?}; first {}; second {}",
                one.skip, one.kept, one.opens, one.first, one.second
            )
        })
        .collect();
    assert!(wrong.is_empty(), "WRONG KEEP in {} of {fired} scenes: {wrong:#?}", wrong.len());
}

#[test]
fn a_tree_and_a_file_in_it_read_by_two_units_in_one_turn_keep_neither_after_a_write_between() {
    let units = [("a", Question::Tree("d".to_owned()), "d/f"), ("b", file("d/f"), "d/f")];
    no_unit_kept(&units, "d/f", |_| {});
}

#[test]
fn a_file_by_its_path_and_by_a_link_read_by_two_units_in_one_turn_keep_neither_after_a_write_between() {
    let units = [("a", file("one/in"), "one/in"), ("b", file("link/in"), "link/in")];
    let put = |scratch: &Scratch| {
        scratch.write("one/in", "1");
        std::os::unix::fs::symlink("one", scratch.path("link")).unwrap();
    };
    no_unit_kept(&units, "one/in", put);
}

/// The link pair with the write placed: at the first open by the second unit's path, which comes after the first unit's
/// record was made, its check too, and before the second unit's read. In both orders.
#[test]
fn a_file_by_its_path_and_by_a_link_written_after_the_first_record_keeps_neither() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let units = [("a", file("one/in"), "one/in"), ("b", file("link/in"), "link/in")];
    let put = |scratch: &Scratch| {
        scratch.write("one/in", "1");
        std::os::unix::fs::symlink("one", scratch.path("link")).unwrap();
    };
    let mut wrong = Vec::new();
    for order in [units.to_vec(), units.iter().rev().cloned().collect()] {
        let one = scene(&order, "one/in", put, 0, true);
        assert!(one.fired, "UNKNOWN: the second path never opened the file: {:?}; {}", one.opens, one.first);
        println!(
            "PLACED order {:?}: opens {:?}; first {}; second {}",
            order.iter().map(|one| one.0).collect::<Vec<_>>(),
            one.opens,
            one.first,
            one.second
        );
        if !one.kept.is_empty() {
            wrong.push(format!(
                "order {:?}: kept {:?}, opens {:?}; second {}",
                order.iter().map(|one| one.0).collect::<Vec<_>>(),
                one.kept,
                one.opens,
                one.second
            ));
        }
    }
    assert!(wrong.is_empty(), "WRONG KEEP: {wrong:#?}");
}

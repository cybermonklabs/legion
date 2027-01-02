//! A file that somebody writes after the engine looked at it and before the engine read it, in the turn that makes the record
//! of the unit that read it. Its own binary, since it takes the place of `open64` for the whole process.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question};
use std::ffi::{CStr, CString, c_char, c_int, c_uint};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// The path to write, the text to write into it, and how many opens of it to let pass first.
struct Armed {
    path: CString,
    text: &'static [u8],
    skip: usize,
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// Each open of the armed path, in turn, and where the text was written.
static OPENS: Mutex<Vec<&'static str>> = Mutex::new(Vec::new());
/// The two tests share `ARMED`: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// Every `File::open` of this process comes here (the standard library calls `open64`). Where it opens the armed path, after
/// `skip` such opens, the text is written into the file first, once, and the open goes on.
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
            && one.path.as_c_str() == asked
        {
            let mut opens = OPENS.lock().unwrap_or_else(PoisonError::into_inner);
            if one.skip > 0 {
                one.skip -= 1;
                opens.push("open");
            } else {
                // SAFETY: a path that ends with a zero, and a buffer of that length.
                unsafe {
                    let flags = libc::O_WRONLY | libc::O_TRUNC | libc::O_CLOEXEC;
                    let fd = libc::syscall(libc::SYS_openat, libc::AT_FDCWD, one.path.as_ptr(), flags, 0);
                    let fd = c_int::try_from(fd).unwrap_or(-1);
                    assert!(fd >= 0, "the armed path can't be opened to write");
                    let wrote = libc::write(fd, one.text.as_ptr().cast(), one.text.len());
                    assert_eq!(usize::try_from(wrote).ok(), Some(one.text.len()));
                    libc::close(fd);
                }
                opens.push("WRITTEN, then open");
                *armed = None;
            }
        }
    }
    // SAFETY: the arguments of `open64`, as given.
    let fd = unsafe { libc::syscall(libc::SYS_openat, libc::AT_FDCWD, path, flags, mode) };
    c_int::try_from(fd).unwrap_or(-1)
}

fn arm(scratch: &Scratch, path: &str, text: &'static [u8], skip: usize) {
    let path = CString::new(scratch.path(path).into_os_string().into_encoded_bytes()).unwrap();
    OPENS.lock().unwrap_or_else(PoisonError::into_inner).clear();
    *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = Some(Armed { path, text, skip });
}

/// `a` reads `f`, which says `1`, and makes `out/a` of it. After its run, and before the engine opened `f` for the `skip`th
/// time since, somebody writes `two` into `f`: so in the turn that makes `a`'s record, after the engine looked at `f` for that
/// record (a look comes before each open of it) and before it read what `f` holds. What `a` made rests on `1`. So the record
/// can't keep `a` with `two`: it is incomplete, or says `1`, and the next run runs `a` and makes `out/a` of `two`.
fn written_between_look_and_read(skip: usize) {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("f", "1");
    later();
    let arms = std::cell::Cell::new(true);
    let run = |name: &str| {
        scratch.write("out/a", &scratch.read("f"));
        if arms.replace(false) {
            arm(&scratch, "f", b"two", skip);
        }
        with_path(done(name, vec![Asked::Alone(file("f"))]), "text", "out/a")
    };
    let mut plugin = Closures::new(vec![unit("a")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    let opens = OPENS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let unfired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_some();
    assert!(
        !unfired,
        "skip {skip}: UNKNOWN, the engine opened `f` only {} times after the run: {opens:?}",
        opens.len()
    );
    assert!(matches!(ends["a"], End::Ran(..)), "skip {skip}: {ends:?}");
    assert_eq!([scratch.read("out/a"), scratch.read("f")], ["1", "two"], "skip {skip}: the write came after the run");
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(
        matches!(ends["a"], End::Ran(..)),
        "skip {skip}: WRONG KEEP, `a` was kept with `f` at `two` though it made `out/a` of `1`; opens {opens:?}: {ends:?}"
    );
    assert_eq!(scratch.read("out/a"), "two", "skip {skip}: {ends:?}");
}

#[test]
fn a_file_written_after_the_look_for_a_record_and_before_its_first_open_keeps_no_unit() {
    written_between_look_and_read(0);
}

#[test]
fn a_file_written_after_the_look_for_a_record_and_before_its_second_open_keeps_no_unit() {
    written_between_look_and_read(1);
}

/// What came of one scene of [`written_in_one_turn`].
struct Seen {
    skip: usize,
    opens: Vec<&'static str>,
    fired: bool,
    first: String,
    second: String,
    kept: Vec<String>,
}

/// `units` each read `read` (the question `asks` names it) and make `out/<unit>` of it, all in one request, so that their
/// ends come together. `read` says `1` and was written just now. After the last run, and before the engine opened `read` for
/// the `skip`th time since, somebody writes `two` into it. Each unit made its output of `1`, so none may be kept at the next
/// run. Gives the units that were kept.
fn written_in_one_turn(units: &[&str], asks: &Question, read: &str, skip: usize) -> Seen {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write(read, "1");
    let left = std::cell::Cell::new(units.len());
    let run = |name: &str| {
        let out = format!("out/{name}");
        scratch.write(&out, &scratch.read(read));
        // The last unit of the first run arms the write. A unit that runs again at the next run, as it has to, arms nothing.
        if left.replace(left.get().saturating_sub(1)) == 1 {
            arm(&scratch, read, b"two", skip);
        }
        with_path(done(name, vec![Asked::Alone(asks.clone())]), "text", &out)
    };
    let mut plugin = Closures::new(units.iter().map(|name| unit(name)).collect(), |_, asked| yes(asked), run);
    plugin.takes = units.len();
    let first = scratch.drive(&mut plugin);
    let opens = OPENS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let fired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_none();
    let made: Vec<String> = units.iter().map(|name| scratch.read(&format!("out/{name}"))).collect();
    assert!(made.iter().all(|one| one == "1"), "skip {skip}: {made:?} {first:?}");
    later();
    let second = scratch.drive(&mut plugin);
    let kept = if fired && scratch.read(read) == "two" {
        units.iter().filter(|name| !matches!(second[**name], End::Ran(..))).map(|name| (*name).to_owned()).collect()
    } else {
        Vec::new()
    };
    Seen { skip, opens, fired, first: format!("{first:?}"), second: format!("{second:?}"), kept }
}

/// Each `skip` from 0 until one where the write never came: no unit may be kept.
fn no_unit_kept(units: &[&str], asks: &Question, read: &str) {
    let mut seen = Vec::new();
    for skip in 0..8 {
        let one = written_in_one_turn(units, asks, read, skip);
        let fired = one.fired;
        seen.push(one);
        if !fired {
            break;
        }
    }
    assert!(seen[0].fired, "UNKNOWN: the engine never opened {read} after the runs");
    let wrong: Vec<&Seen> = seen.iter().filter(|one| !one.kept.is_empty()).collect();
    let say = |one: &&Seen| {
        format!(
            "skip {}: kept {:?}, opens {:?}; first {}; second {}",
            one.skip, one.kept, one.opens, one.first, one.second
        )
    };
    let fired = seen.iter().filter(|one| one.fired).count();
    assert!(
        wrong.is_empty(),
        "WRONG KEEP in {} of {fired} scenes: {:?}",
        wrong.len(),
        wrong.iter().map(say).collect::<Vec<_>>()
    );
}

#[test]
fn a_file_that_two_units_read_written_between_their_records_keeps_neither() {
    no_unit_kept(&["a", "b"], &file("f"), "f");
}

#[test]
fn a_file_of_a_tree_written_between_the_look_and_the_read_keeps_no_unit() {
    no_unit_kept(&["a"], &Question::Tree("d".to_owned()), "d/f");
}

#[test]
fn a_file_of_a_tree_that_two_units_read_written_between_their_records_keeps_neither() {
    no_unit_kept(&["a", "b"], &Question::Tree("d".to_owned()), "d/f");
}

/// The same for what a host read before the engine began (`Engine::as_read`): somebody writes the file while the engine is asked
/// how it was, after it looked at the file and before it read it. The host read `1`, so the engine may not say that it read `two`.
#[test]
fn a_file_written_after_the_look_for_a_host_and_before_the_read_is_not_what_the_host_read() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("f", "1");
    later();
    let (then, at) = (Instant::now(), SystemTime::now());
    let engine = scratch.engine_of_host();
    engine.share_looks();
    arm(&scratch, "f", b"two", 0);
    let read = engine.as_read(then, at, vec![file("f")]).unwrap();
    let unfired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_some();
    assert!(!unfired && scratch.read("f") == "two", "UNKNOWN: the engine did not open the file");
    assert_eq!(read[0].1, None, "the host read `1`");
}

//! The lock of a project while a program is just being started. The child here has all that this process has open, so this is a
//! program of its own.

use incremental::Result;
use incremental::world::World;
use std::fs;
use std::path::PathBuf;
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::time::{Duration, Instant};

/// A child gets what each thread here has open, so also the lock of a test beside its own.
static ONE_BY_ONE: Mutex<()> = Mutex::new(());

fn alone() -> MutexGuard<'static, ()> {
    ONE_BY_ONE.lock().unwrap_or_else(PoisonError::into_inner)
}

/// A program that is being started, before it runs its own code.
struct HalfStarted(libc::pid_t);

impl HalfStarted {
    fn new(for_ms: u32) -> Self {
        // SAFETY: the child calls nothing but these two, which any child may call after a fork.
        unsafe {
            let child = libc::fork();
            if child == 0 {
                libc::usleep(for_ms * 1000);
                libc::_exit(0);
            }
            Self(child)
        }
    }

    fn ended(self) {
        // SAFETY: the child is this test's own, and nobody else waits for it.
        assert_eq!(unsafe { libc::waitpid(self.0, std::ptr::null_mut(), 0) }, self.0);
        std::mem::forget(self);
    }
}

/// Also where a test fails, since it has the output of the test open too.
impl Drop for HalfStarted {
    fn drop(&mut self) {
        // SAFETY: as above.
        unsafe {
            libc::kill(self.0, libc::SIGKILL);
            libc::waitpid(self.0, std::ptr::null_mut(), 0);
        }
    }
}

fn root(name: &str) -> PathBuf {
    let root = std::env::temp_dir().join(format!("incremental-lock-{name}-{}", std::process::id()));
    fs::create_dir_all(&root).unwrap();
    root
}

/// How the lock is refused, and after how long.
fn refused<T>(lock: impl FnOnce() -> Result<T>) -> (String, Duration) {
    let begin = Instant::now();
    (lock().err().expect("it is refused").to_string(), begin.elapsed())
}

#[test]
fn a_program_that_is_being_started_keeps_nobody_out() {
    let (_alone, root) = (alone(), root("starts"));
    let world = World::new(&root);
    let lock = world.lock().unwrap();
    let child = HalfStarted::new(60);
    drop(lock);
    drop(world.lock().expect("the lock of a killed engine is gone after a moment"));
    child.ended();
    fs::remove_dir_all(root).unwrap();
}

/// The child stands for what a killed engine started: it has the lock, and nothing that says that an engine lives.
#[test]
fn who_waits_can_tell_an_engine_that_lives_from_what_a_killed_one_started() {
    let (_alone, root) = (alone(), root("left"));
    let new = || World::new(&root);
    // The mark comes after this, so the child has none.
    let (lock, child) = new().lock_beside(|| Ok(HalfStarted::new(600_000))).unwrap();
    let child = child.expect("nobody else was there");

    let (other, was_alone) = new().lock_beside(|| Ok(())).unwrap();
    assert!(was_alone.is_none() && new().lock_if_alone().unwrap().is_none());
    let (why, soon) = refused(|| new().lock());
    assert_eq!(why, format!("another engine works in {}", root.display()));

    drop((lock, other));
    let left = format!(
        "an engine that worked in {} was killed, and something that it started has not ended yet",
        root.display()
    );
    let (why, late) = refused(|| new().lock());
    let (beside, beside_late) = refused(|| new().lock_beside(|| -> Result<()> { panic!("it is not alone") }));
    if cfg!(target_os = "linux") {
        assert_eq!((&why, &beside), (&left, &left));
        println!("refused after {soon:?} where an engine lives, else after {late:?} and {beside_late:?}");
        assert!(
            late > Duration::from_millis(2500) && beside_late > Duration::from_millis(2500),
            "{late:?}, {beside_late:?}"
        );
        assert!(soon < late, "{soon:?}, {late:?}");
    }

    drop(child);
    assert_eq!(new().lock_beside(|| Ok("alone")).unwrap().1, Some("alone"));
    fs::remove_dir_all(root).unwrap();
}

/// What is left ends while the next one waits.
#[test]
#[cfg(target_os = "linux")]
fn the_next_engine_waits_for_what_a_killed_one_started() {
    let (_alone, root) = (alone(), root("ends"));
    for is_beside in [false, true] {
        let (lock, child) = World::new(&root).lock_beside(|| Ok(HalfStarted::new(1200))).unwrap();
        drop(lock);
        let world = World::new(&root);
        let was_alone =
            if is_beside { world.lock_beside(|| Ok(())).unwrap().1 } else { world.lock().map(|_| Some(())).unwrap() };
        assert_eq!(was_alone, Some(()));
        child.expect("nobody else was there").ended();
    }
    fs::remove_dir_all(root).unwrap();
}

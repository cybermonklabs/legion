//! The lock of a project while a program is just being started. The child here has all that this process has open, so this is a
//! program of its own.

use incremental::world::World;
use std::fs;

/// A program that is being started, before it runs its own code.
fn half_started(for_ms: u32) -> libc::pid_t {
    // SAFETY: the child calls nothing but these two, which any child may call after a fork.
    unsafe {
        let child = libc::fork();
        if child == 0 {
            libc::usleep(for_ms * 1000);
            libc::_exit(0);
        }
        child
    }
}

fn ended(child: libc::pid_t) {
    // SAFETY: the child is this test's own, and nobody else waits for it.
    assert_eq!(unsafe { libc::waitpid(child, std::ptr::null_mut(), 0) }, child);
}

#[test]
fn a_program_that_is_being_started_keeps_nobody_out() {
    let root = std::env::temp_dir().join(format!("incremental-lock-{}", std::process::id()));
    fs::create_dir_all(&root).unwrap();
    let world = World::new(&root);
    // Much longer than an engine waits
    let (lock, child) = world.lock_beside(|| Ok(half_started(3000))).unwrap();
    let child = child.expect("nobody else was there");
    let (other, was_alone) = World::new(&root).lock_beside(|| Ok(())).unwrap();
    assert!(was_alone.is_none() && World::new(&root).lock_if_alone().unwrap().is_none());
    let refused = World::new(&root).lock().unwrap_err().to_string();
    assert!(refused.contains("another engine works in"), "{refused}");
    drop((lock, other));
    ended(child);
    let lock = world.lock().unwrap();
    let child = half_started(60);
    drop(lock);
    drop(world.lock().expect("the lock of a killed engine is gone after a moment"));
    ended(child);
    fs::remove_dir_all(root).unwrap();
}

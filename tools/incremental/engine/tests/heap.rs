//! A process of one thread with less memory than [`in_large_pages`](incremental::memory::in_large_pages) wants room for. It has
//! no harness, since that runs each test on a thread of its own, and such a thread has another heap.

use std::process::{Command, ExitCode};

/// Says that this process is the one with the limit.
const LIMITED: &str = "HEAP_IS_LIMITED";
const NAME: &str = "a_process_with_no_room_for_such_a_heap_has_the_memory_that_it_had";

fn main() -> ExitCode {
    if std::env::var_os(LIMITED).is_some() {
        incremental::memory::in_large_pages();
        let pieces: Vec<Box<[u8; 100]>> =
            (0..1_000_000).map(|at| Box::new([u8::try_from(at % 251).unwrap(); 100])).collect();
        assert!(pieces.iter().enumerate().all(|(at, piece)| usize::from(piece[99]) == at % 251));
        return ExitCode::SUCCESS;
    }
    let mut command = Command::new("/bin/sh");
    command.args(["-c", "ulimit -v 900000 && exec \"$0\""]).arg(std::env::current_exe().unwrap()).env(LIMITED, "1");
    let ran = command.output().unwrap();
    let is_right = ran.status.success();
    println!("test {NAME} ... {}", if is_right { "ok" } else { "FAILED" });
    if !is_right {
        println!("{}: {}", ran.status, String::from_utf8_lossy(&ran.stderr));
    }
    let (word, passed) = if is_right { ("ok", 1) } else { ("FAILED", 0) };
    println!("test result: {word}. {passed} passed; {} failed; 0 ignored", 1 - passed);
    if is_right { ExitCode::SUCCESS } else { ExitCode::FAILURE }
}

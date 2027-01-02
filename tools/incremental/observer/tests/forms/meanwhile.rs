//! What somebody else changes after the work used it and before the work ends. The work ends well, and a run after that
//! would not. So a record that has the answer from after the work says that nothing changed.

use super::rights::{READ, RUN, WRITE, fresh};
use super::{Form, Must, mode, odd};
use std::fs;
use std::path::Path;

fn right() -> Must {
    Must::RunAlways("whether it may be used so changed while the work ran".to_owned())
}

fn content() -> Must {
    Must::RunAlways("its content changed while the work ran".to_owned())
}

fn names() -> Must {
    Must::RunAlways("its list of names changed while the work ran".to_owned())
}

/// One way to use a right that is taken away meanwhile, with what must follow, or that is missing and is given meanwhile.
/// The change is that it stays so.
fn way(name: &'static str, words: &[&str], at: &'static str, modes: (u32, u32), lost: fn() -> Must) -> [Form; 2] {
    [(modes.0, modes.1, lost as fn() -> Must), (modes.1, modes.0, right)].map(|(before, after, must)| {
        let set = move |to: u32| {
            move |d: &Path| {
                fresh(d);
                mode(d, at, to);
            }
        };
        let words = [&["and-waits"], words].concat();
        odd(name, &words, must()).ready(set(before)).meanwhile(move |d| mode(d, at, after)).change(set(after))
    })
}

/// Every form. They show something only where the rights of a file bind the user: see [`super::rights_bind`].
pub fn forms() -> Vec<Form> {
    let flags = |flags: i32| flags.to_string();
    // It has the same names before and after, so only its times say that somebody was there.
    let no_names = || Must::RunAlways("somebody else moved this directory or gave it other rights".to_owned());
    let directory = flags(libc::O_RDONLY | libc::O_DIRECTORY);
    let mut all = vec![
        // The control: the wait itself is no question and no gap.
        odd("nothing changes meanwhile", &["and-waits", "read", "{d}/a"], Must::Keep)
            .ready(fresh)
            .change(fresh)
            .meanwhile(|_| ()),
        odd("a file that it read is another", &["and-waits", "read", "{d}/a"], content())
            .ready(fresh)
            .meanwhile(|d| fs::write(d.join("a"), "new").unwrap())
            .change(|d| {
                fresh(d);
                fs::write(d.join("a"), "new").unwrap();
            }),
        odd("a directory that it listed has one more name", &["and-waits", "names", "{d}/s"], names())
            .ready(fresh)
            .meanwhile(|d| fs::write(d.join("s/new"), "").unwrap())
            .change(|d| {
                fresh(d);
                fs::write(d.join("s/new"), "").unwrap();
            }),
        // The time of a name hides the time of the mode.
        odd("a directory is shut, and then gets one more name", &["and-waits", "opens", &directory, "{d}/s"], right())
            .ready(fresh)
            .meanwhile(|d| {
                mode(d, "s", 0o377);
                fs::write(d.join("s/new"), "").unwrap();
            })
            .change(|d| {
                fresh(d);
                mode(d, "s", 0o377);
            }),
    ];
    // A file.
    let written = ["opens", &flags(libc::O_WRONLY), "{d}/empty"].map(str::to_owned);
    let written: Vec<&str> = written.iter().map(String::as_str).collect();
    all.extend(way("a file opened to write", &written, "empty", WRITE, right));
    let [lost, given] = way("a file opened to read", &["opens", "0", "{d}/a"], "a", READ, content);
    all.extend([lost, Form { must: content(), ..given }]);
    all.extend(way("whether a file may be written", &["may", "access", "2", "{d}/a"], "a", WRITE, right));
    all.extend(way("whether a file may be run", &["may", "access", "1", "{d}/tool"], "tool", RUN, right));
    all.extend(way("a program that is run", &["exec", "{d}/tool"], "tool", RUN, right));
    all.extend(way("a program run by the other call", &["tries", "execveat", "{d}/tool"], "tool", RUN, right));
    // A directory.
    all.extend(way("a directory opened and not listed", &["opens", &directory, "{d}/s"], "s", READ, right));
    all.extend(way("a directory that is listed", &["names", "{d}/s"], "s", READ, names));
    all.extend(way("an empty directory that is listed", &["names", "{d}/s/empty"], "s/empty", READ, no_names));
    all.extend(way("whether a directory may be read", &["may", "access", "4", "{d}/s"], "s", READ, right));
    all.extend(way("news of a directory", &["tries", "inotify_add_watch", "{d}/s"], "s", READ, right));
    all.extend(way("a directory that it goes into", &["tries", "chdir", "{d}/s"], "s", RUN, right));
    all.extend(way("a look behind it", &["tries", "stat", "{d}/s/a"], "s", RUN, content));
    all.extend(way("a look behind it at nothing", &["tries", "stat", "{d}/s/none"], "s", RUN, content));
    let new = flags(libc::O_WRONLY | libc::O_CREAT);
    all.extend(way("a new file", &["opens", &new, "{d}/s/new"], "s", WRITE, right));
    let own = ["list-with-own", "{d}/s/empty"];
    all.extend(way("a directory listed with its own name only", &own, "s/empty", READ, no_names));
    all
}

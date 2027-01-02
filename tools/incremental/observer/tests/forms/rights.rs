//! What the work may do with a path. The content of a file and the names in a directory are the same without the right, so
//! each form takes only the right away, or gives it. The kernel says what this user may, and root may nearly all.

use super::{Form, Must, empty, mode, odd, program, sh};
use std::fs;
use std::os::unix::fs::symlink;
use std::path::Path;

/// The files of each form.
pub(super) fn fresh(d: &Path) {
    empty(d);
    for dir in ["s/empty", "s/full/below", "t"] {
        fs::create_dir_all(d.join(dir)).unwrap();
    }
    for (name, text) in [("a", "old"), ("s/a", "old"), ("empty", "")] {
        fs::write(d.join(name), text).unwrap();
        mode(d, name, 0o644);
    }
    let made = std::process::Command::new("/usr/bin/mkfifo").arg(d.join("p")).status();
    assert!(made.unwrap().success());
    program(&d.join("tool"), "#!/bin/sh\necho ran");
}

/// The mode of what has the right, with it and without it. The one without gives it to all others, so the bits alone do not
/// say who may.
pub(super) const WRITE: (u32, u32) = (0o755, 0o577);
pub(super) const RUN: (u32, u32) = (0o755, 0o677);
pub(super) const READ: (u32, u32) = (0o755, 0o377);

/// One way to use a right: it is taken away, and it was missing and is given.
fn way(name: &'static str, words: &[&str], at: &'static str, modes: (u32, u32), says: &str) -> [Form; 2] {
    [(modes.0, modes.1), (modes.1, modes.0)].map(|(before, after)| {
        let set = move |to: u32| {
            move |d: &Path| {
                fresh(d);
                mode(d, at, to);
            }
        };
        odd(name, words, Must::Run(says.to_owned()))
            .ready(set(before))
            .change(set(after))
            // A form that moves it away is another one at its second run.
            .in_place(move |d| {
                if d.join(at).exists() {
                    mode(d, at, after)
                }
            })
    })
}

/// Every form. They show something only where the rights of a file bind the user: see [`super::rights_bind`].
pub fn forms() -> Vec<Form> {
    let flags = |flags: i32| flags.to_string();
    let mut all = Vec::new();

    // A file that is there. The content says whether it may be read.
    for (name, how) in [
        ("a file opened to write", libc::O_WRONLY),
        ("a file opened to read and write", libc::O_RDWR),
        ("a file opened to write at its end", libc::O_WRONLY | libc::O_APPEND),
        ("a file opened to write, and made where it is missing", libc::O_WRONLY | libc::O_CREAT),
        ("a file opened to write anew", libc::O_WRONLY | libc::O_CREAT | libc::O_TRUNC),
        ("a file opened to read, and cut", libc::O_RDONLY | libc::O_TRUNC),
    ] {
        all.extend(way(name, &["opens", &flags(how), "{d}/empty"], "empty", WRITE, "whether it may write empty"));
    }
    all.extend(way(
        "a file made anew by the old call",
        &["tries", "creat", "{d}/empty"],
        "empty",
        WRITE,
        "whether it may write empty",
    ));
    let [lost, given] = way("a file opened to read", &["opens", "0", "{d}/a"], "a", READ, "file a");
    let again = |d: &Path| {
        fresh(d);
        mode(d, "a", READ.1);
    };
    let anew = odd("a file that it may not read, made anew", &["opens", "0", "{d}/a"], Must::Run("file a".to_owned()));
    all.extend([lost, given.unread(), anew.ready(again).change(again).unread()]);
    let a = |name, words: &[&str]| way(name, words, "a", WRITE, "whether it may write a");
    all.extend(a("a file cut by its path", &["tries", "truncate", "{d}/a", "unread"]));
    for call in ["setxattr", "lsetxattr", "removexattr", "lremovexattr"] {
        all.extend(a("an attribute of a file", &["tries", call, "{d}/a", "unread"]));
    }
    // The answer of a call that only asks.
    for call in ["access", "faccessat", "faccessat2"] {
        all.extend(a("whether a file may be written", &["may", call, "2", "{d}/a"]));
        all.extend(way("whether a file may be read", &["may", call, "4", "{d}/a"], "a", READ, "whether it may read a"));
        all.extend(way(
            "whether it may be run",
            &["may", call, "1", "{d}/tool"],
            "tool",
            RUN,
            "whether it may run tool",
        ));
        for (right, modes, says) in [("4", READ, "read s"), ("2", WRITE, "write s"), ("1", RUN, "run s")] {
            let says = format!("whether it may {says}");
            all.extend(way("what may be done in a directory", &["may", call, right, "{d}/s"], "s", modes, &says));
        }
    }
    all.extend(way("a program that is run", &["exec", "{d}/tool"], "tool", RUN, "whether it may run tool"));
    all.extend(way("a program run by the other call", &["tries", "execveat", "{d}/tool"], "tool", RUN, "run tool"));
    // A pipe with a name has no content that a record could hold, so to open one is a gap, and to ask is none.
    all.extend(way("whether a pipe may be written", &["may", "access", "2", "{d}/p"], "p", WRITE, "write p"));

    // The names in a directory: something is made there, taken away or moved.
    let s = |name, words: &[&str]| way(name, words, "s", WRITE, "whether it may write s");
    all.extend(s("a new file", &["opens", &flags(libc::O_WRONLY | libc::O_CREAT), "{d}/s/new"]));
    all.extend(s(
        "a new file, and none that is there",
        &["opens", &flags(libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL), "{d}/s/new"],
    ));
    all.extend(s("a file with no name", &["opens", &flags(libc::O_WRONLY | libc::O_TMPFILE), "{d}/s"]));
    for call in ["creat", "mkdir", "mkdirat", "mknod", "mknodat", "symlink", "symlinkat"] {
        all.extend(s("something new", &["tries", call, "{d}/s/new", "to"]));
    }
    all.extend(s("the address of a server", &["serves", "s/new"]));
    for call in ["link", "linkat", "rename", "renameat", "renameat2"] {
        all.extend(s("a new name", &["tries", call, "{d}/s/new", "{d}/a"]));
    }
    all.extend(s("a new name in the place of another", &["tries", "rename", "{d}/s/a", "{d}/a"]));
    all.extend(s("a name moved out of it", &["tries", "rename", "{d}/t/new", "{d}/s/a"]));
    for call in ["unlink", "unlinkat"] {
        all.extend(s("a name taken away", &["tries", call, "{d}/s/a", "unread"]));
    }
    all.extend(s("a directory taken away", &["tries", "rmdir", "{d}/s/empty", "unread"]));
    // What `..` in a directory leads to changes with a move to another one, so the right to write there counts too. But a
    // directory that the work did not make and moves is a gap by itself.
    let moved = ["tries", "rename", "{d}/t/full", "{d}/s/full"];
    all.extend(way("a directory moved to another one", &moved, "s/full", WRITE, "").map(|form| Form {
        must: Must::RunAlways("the work moved a directory that it did not make".to_owned()),
        ..form
    }));

    // A directory that is opened, listed or gone through.
    let directory = flags(libc::O_RDONLY | libc::O_DIRECTORY);
    let list = |name, words: &[&str], says| way(name, words, "s", READ, says);
    all.extend(list("a directory opened and not listed", &["opens", &directory, "{d}/s"], "whether it may read s"));
    // Its names, or that it may not have them.
    all.extend(list("a directory that is listed", &["names", "{d}/s"], " s: was "));
    all.extend(list("news of a directory", &["tries", "inotify_add_watch", "{d}/s"], "whether it may read s"));
    let through = |name, words: &[&str]| way(name, words, "s", RUN, "whether it may run s");
    all.extend(through("a directory that it goes into", &["tries", "chdir", "{d}/s"]));
    all.extend(through("the same by a descriptor", &["tries", "fchdir", "{d}/s"]));
    let look = |name, at: &str, says| way(name, &["tries", "stat", at], "s", RUN, says);
    all.extend(look("a look behind it", "{d}/s/a", "file s/a"));
    all.extend(look("a look behind it at nothing", "{d}/s/none", "file s/none"));

    all.extend(others());
    all.extend(of_root());
    all
}

/// Forms that take more than one mode.
fn others() -> Vec<Form> {
    let made = (libc::O_WRONLY | libc::O_CREAT).to_string();
    let linked = |d: &Path| {
        fresh(d);
        symlink("s/new", d.join("l")).unwrap();
    };
    // A file that may not be read, in a directory that nobody gets through: each of the two is refused.
    let shut = |to: u32| {
        move |d: &Path| {
            fresh(d);
            mode(d, "s/a", 0);
            mode(d, "s", to);
        }
    };
    let locked = |d: &Path| {
        fresh(d);
        mode(d, "a", 0o444);
        mode(d, "s", 0o555);
    };
    let own = |name, line| sh(name, line, Must::Keep).ready(locked).change(locked);
    // One is nobody's right, the other is no other right of this user.
    let of_nobody = |d: &Path| {
        fresh(d);
        mode(d, "tool", 0o644);
    };
    let of_others = |d: &Path| {
        fresh(d);
        mode(d, "a", 0o600);
        mode(d, "s", 0o700);
        mode(d, "tool", 0o711);
    };
    let uses_all = "echo x >> a; echo x > s/new; rm s/a; ./tool; ls s";
    vec![
        // Once it is made, the link leads to another file than when the work looked at it, and that is a gap by itself.
        odd("a new file through a link", &["opens", &made, "{d}/l"], Must::Run("whether it may write s".to_owned()))
            .ready(move |d| {
                linked(d);
                mode(d, "s", 0o555);
            })
            .change(linked),
        // Nothing is at the path before and after, but now something can be made there.
        odd(
            "a new file where the directory is missing",
            &["opens", &made, "{d}/none/new"],
            Must::Run("whether it may write none: was nothing".to_owned()),
        )
        .ready(fresh)
        .change(|d| {
            fresh(d);
            fs::create_dir(d.join("none")).unwrap();
        }),
        odd("a look that is refused", &["tries", "stat", "{d}/s/a"], Must::Run("whether it may run s".to_owned()))
            .ready(shut(0o644))
            .change(shut(0o755)),
        odd("a program that nobody may run", &["exec", "{d}/tool"], Must::Run("whether it may run tool".to_owned()))
            .ready(fresh)
            .change(of_nobody),
        // What the group and the others may is no right of this user.
        sh("the rights of others", uses_all, Must::Keep).ready(fresh).change(of_others),
        // The work gives itself the right and takes it back, so only its own call says whether it has it.
        own("a file that it opens up and locks again", "chmod 644 a; echo x >> a; chmod 444 a"),
        own("a directory that it opens up and locks again", "chmod 755 s; echo x > s/x; chmod 555 s"),
        own("a file that it takes away and makes again", "rm -f a; echo x > a; echo y >> a; chmod 444 a"),
        own("what it made and writes again", "echo x > new; echo y >> new; mkdir n; echo z > n/z; rm n/z"),
        // A file of somebody else: that call was refused, so it says nothing. This writes nothing, whoever runs it.
        sh("a file whose mode it can not set", "chmod 755 /usr/bin/env; true >> /usr/bin/env", Must::Keep)
            .ready(fresh)
            .change(fresh),
    ]
}

/// Root may write where the mode says that nobody may, as long as it does not give that up.
fn of_root() -> Vec<Form> {
    let write = libc::O_WRONLY.to_string();
    let without = |at: &'static str, bits: u32| {
        move |d: &Path| {
            fresh(d);
            mode(d, at, bits);
        }
    };
    let gives_up = || Must::RunAlways("identity: ".to_owned());
    vec![
        odd("a file that root opens to write", &["opens", &write, "{d}/a"], Must::Keep)
            .ready(fresh)
            .change(without("a", 0o444))
            .with_root(),
        odd("a program that root runs", &["exec", "{d}/tool"], Must::Run("whether it may run tool".to_owned()))
            .ready(fresh)
            .change(without("tool", 0o644))
            .with_root(),
        odd("root without its rights, to write", &["powerless", "opens", &write, "{d}/a"], gives_up())
            .ready(without("a", 0o444))
            .change(fresh)
            .with_root(),
        odd("root without its rights, to read", &["powerless", "opens", "0", "{d}/a"], gives_up())
            .ready(without("a", 0))
            .change(fresh)
            .with_root(),
        odd("root of a namespace below", &["userns", "{d}/a"], gives_up())
            .ready(without("a", 0))
            .change(fresh)
            .with_root(),
    ]
}

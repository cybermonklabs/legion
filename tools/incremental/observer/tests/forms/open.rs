//! A path by way of what a process has open: a number of an open directory, or where a process is. The recorder is another
//! process, for which the same words lead elsewhere or nowhere.

use super::{Form, Must, empty, odd, sh};
use std::fs;
use std::os::unix::fs::symlink;
use std::path::Path;

fn fresh(d: &Path) {
    empty(d);
    for dir in ["s/below", "t"] {
        fs::create_dir_all(d.join(dir)).unwrap();
    }
    for (at, text) in [("a", "old"), ("s/a", "old in s"), ("s/below/a", "old below"), ("t/a", "old in t")] {
        fs::write(d.join(at), text).unwrap();
    }
    for (at, to) in
        [("fd", "/proc/self/fd"), ("cwd", "/proc/self/cwd"), ("me", "/proc/self"), ("nine", "/proc/self/fd/9")]
    {
        symlink(to, d.join(at)).unwrap();
    }
    symlink("/proc/thread-self/fd", d.join("t/fd")).unwrap();
    symlink("../fd", d.join("t/far")).unwrap();
}

/// The file at `at` is another one.
fn of(form: Form, at: &'static str) -> Form {
    form.ready(fresh).change(move |d| {
        fresh(d);
        fs::write(d.join(at), "new").unwrap();
    })
}

/// Every form.
pub fn forms() -> Vec<Form> {
    let runs = |at: &str| Must::Run(format!("file {at}"));
    let in_s = |name, words: &[&str]| of(odd(name, words, runs("s/a")), "s/a");
    let mut all = Vec::new();
    // Number 9 is an open directory. It is opened to read, or only as a path.
    for how in ["holding", "holding-path"] {
        let held = |name, at: &str| in_s(name, &[how, "{d}/s", "9", "read", at]);
        all.push(held("a file by an open directory", "/proc/self/fd/9/a"));
        all.push(held("the same by the short name", "/dev/fd/9/a"));
        all.push(held("the same by the thread", "/proc/thread-self/fd/9/a"));
        for (call, says) in [
            ("stat", "file s/gone"),
            ("lstat", "link s/gone"),
            ("readlink", "link s/gone"),
            ("access", "file s/gone"),
            ("openat", "file s/gone"),
        ] {
            let words = [how, "{d}/s", "9", "tries", call, "/proc/self/fd/9/gone"];
            let form = odd("something that is not there, by an open directory", &words, Must::Run(says.to_owned()));
            all.push(form.ready(fresh).change(|d| {
                fresh(d);
                fs::write(d.join("s/gone"), "new").unwrap();
            }));
        }
    }
    all.push(of(
        odd(
            "the directory above an open one",
            &["holding", "{d}/s", "9", "read", "/proc/self/fd/9/../a"],
            runs("s/../a"),
        ),
        "a",
    ));
    let one_more = |form: Form| {
        form.ready(fresh).change(|d| {
            fresh(d);
            fs::write(d.join("s/more"), "").unwrap();
        })
    };
    for (words, name) in [
        (&["holding", "{d}/s", "9", "names", "/proc/self/fd/9"][..], "a listing by an open directory"),
        (&["in", "{d}/s", "names", "/proc/self/cwd"], "a listing of where the process is"),
    ] {
        all.push(one_more(odd(name, words, Must::Run("names in s".to_owned()))));
    }
    // Where the process is.
    for at in ["/proc/self/cwd/a", "/proc/thread-self/cwd/a"] {
        all.push(in_s("a file by where the process is", &["in", "{d}/s", "read", at]));
    }
    let root = "/proc/self/root{d}/s/a";
    all.push(in_s("a file by the root of the process", &["read", root]));
    // One path in words, and two files.
    for at in ["s/a", "t/a"] {
        let line = "cd s; cat /proc/self/cwd/a; cd ../t; cat /proc/self/cwd/a";
        all.push(of(sh("two files by one path", line, runs(at)), at));
        let line = "exec 3< s; cat /proc/self/fd/3/a; exec 3< t; cat /dev/fd/3/a";
        all.push(of(sh("two files by one number", line, runs(at)), at));
    }
    // A child has the number, and another program too. A process asks for what its parent has.
    all.push(in_s(
        "a child by an open directory",
        &["holding", "{d}/s", "9", "in", "{d}/t", "child", "read", "/proc/self/fd/9/a"],
    ));
    for line in [
        "exec 3< s; cd t; cat /proc/self/fd/3/a",
        "exec 3< s; cd t; cat /dev/fd/3/a",
        "exec 3< s; (cat /proc/$$/fd/3/a 3<&-); true",
        "cd s; (cd ../t; cat /proc/$$/cwd/a); true",
    ] {
        all.push(of(sh("another program by what the shell has", line, runs("s/a")), "s/a"));
    }
    // A link of somebody's own that leads there. The recorder does not see where, and says so.
    let by_a_link = "a link that leads to what the process has open";
    let another_way = || Must::RunAlways("by another way".to_owned());
    for words in [
        ["holding", "{d}/s", "9", "read", "{d}/fd/9/a"],
        ["holding", "{d}/s", "9", "read", "{d}/fd/9/below/a"],
        ["holding", "{d}/s", "9", "read", "{d}/nine/a"],
        ["holding", "{d}/s/a", "9", "read", "{d}/nine"],
        ["holding", "{d}/s/a", "9", "read", "{d}/fd/9"],
        ["holding", "{d}/s", "9", "read", "{d}/me/fd/9/a"],
        ["holding", "{d}/s", "9", "read", "{d}/t/fd/9/a"],
        ["holding", "{d}/s", "9", "read", "{d}/t/far/9/a"],
        ["holding", "{d}/s", "9", "look", "{d}/fd/9/a"],
        ["holding", "{d}/s", "9", "names", "{d}/fd/9"],
        ["holding", "{d}/s", "9", "link", "{d}/fd/9/gone"],
    ] {
        all.push(of(odd(by_a_link, &words, another_way()), "s/a"));
    }
    // What the work changes there.
    for words in [
        ["tries", "mkdir", "{d}/fd/9/new", "unread"],
        ["tries", "symlink", "{d}/fd/9/new", "to"],
        ["tries", "link", "{d}/fd/9/new", "{d}/a"],
        ["tries", "rename", "{d}/fd/9/new", "{d}/a"],
        ["tries", "rename", "{d}/new", "{d}/fd/9/a"],
        ["tries", "unlink", "{d}/fd/9/a", "unread"],
        ["tries", "truncate", "{d}/fd/9/a", "unread"],
        ["tries", "chmod", "{d}/fd/9/a", "unread"],
        ["tries", "chdir", "{d}/fd/9/below", ""],
        ["opens", "65", "{d}/fd/9/new", ""],
        ["may", "access", "2", "{d}/fd/9/a"],
    ] {
        let words = [&["holding", "{d}/s", "9"], &words[..]].concat();
        all.push(of(odd(by_a_link, &words, another_way()), "s/a"));
    }
    for at in ["{d}/cwd/a", "{d}/me/cwd/a", "{d}/cwd/none"] {
        let form = odd("a link that leads to where the process is", &["in", "{d}/s", "read", at], another_way());
        all.push(of(form, "s/a"));
    }
    // A link that leads nowhere at all is no such one.
    let nowhere = odd("a link that leads nowhere", &["read", "{d}/dead/a"], Must::Keep);
    let dead = |d: &Path| {
        fresh(d);
        symlink("none/here", d.join("dead")).unwrap();
    };
    all.push(nowhere.ready(dead).change(dead));
    all
}

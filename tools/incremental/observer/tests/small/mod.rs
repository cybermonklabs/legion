//! The work does something small to a path, or tries to and is refused. That makes nothing else about the path its own.

use super::{Case, both, changed, file, gap, link, odd, once_ready, remove, sh};
use crate::Want;
use std::fs;
use std::os::unix::fs::symlink;

pub fn cases() -> Vec<Case> {
    let dir = || file("s/a", "old");
    let more = || file("s/b", "old");
    let data = || both(file("data", "old"), link("l", "data"));
    let versions = || both(both(file("v1/x", "old"), file("v2/x", "old")), link("cur", "v2"));
    vec![
        sh("a listing after its mode was set", "chmod 755 s; ls s", changed("names in s")).setup(dir()).change(more()),
        sh("a listing after its time was set", "touch s; ls s", changed("names in s")).setup(dir()).change(more()),
        sh("a listing after a link to it was touched", "touch -h l; ls s", changed("names in s"))
            .setup(both(dir(), link("l", "s")))
            .change(more()),
        sh("a listing after the directory could not be removed", "rmdir s 2>/dev/null; ls s", changed("names in s"))
            .setup(dir())
            .change(more()),
        sh("a copy of a tree over a directory, then a listing", "cp -a from/. s; ls s", changed("names in s"))
            .setup(both(dir(), file("from/a", "old")))
            .change(more())
            .leaves(),
        sh("whether a directory was empty", "rmdir s 2>/dev/null && echo removed || echo kept", changed("names in s"))
            .setup(|d| fs::create_dir(d.join("s")).unwrap())
            .change(dir())
            .leaves(),
        sh("what a link led to, after it was removed", "rm l; cat data", changed("file data"))
            .setup(data())
            .change(both(file("data", "new"), link("l", "data")))
            .leaves(),
        sh("the same, through a new link", "rm -f l; ln -s data l; cat l", changed("file data"))
            .setup(data())
            .change(file("data", "new"))
            .leaves(),
        sh("the same, after something was moved over the link", "echo x > t; mv t l; cat data", changed("file data"))
            .setup(data())
            .change(both(file("data", "new"), link("l", "data")))
            .leaves(),
        sh("the version that a link led to before it was turned", "ln -sfn v2 cur; ls v1", changed("names in v1"))
            .setup(both(versions(), link("cur", "v1")))
            .change(both(file("v1/y", ""), link("cur", "v1")))
            .leaves(),
        sh("the version to which a link was turned once more", "ln -sfn v2 cur; ls cur/", changed("names in v2"))
            .setup(versions())
            .change(file("v2/y", "")),
        sh("where a link leads, after its file was touched", "touch l; readlink l", changed("link l"))
            .setup(data())
            .change(both(file("other", "old"), link("l", "other"))),
        sh(
            "a file read out of a directory that is gone since",
            "mkdir b; cd b; cat ../data; cd ..; rmdir b",
            changed("file data"),
        )
        .setup(data())
        .change(file("data", "new")),
        odd("an outsider removes a file that was read", &["slow-read", "{d}/a"], gap("moved: a"))
            .setup(file("a", "old"))
            .during(once_ready(remove("a"))),
        sh("behind a second name of a link", "ln l m; cat m/a", changed("file s/a"))
            .setup(both(dir(), link("l", "{d}/s")))
            .change(both(file("s/a", "new"), remove("m")))
            .leaves(),
        sh("behind a link in a tree of second names", "cp -al from to; cat to/lib/a", changed("file s/a"))
            .setup(both(both(dir(), file("from/x", "")), link("from/lib", "{d}/s")))
            .change(both(file("s/a", "new"), |d| fs::remove_dir_all(d.join("to")).unwrap()))
            .leaves(),
        sh(
            "a file in the place to which a link led before",
            "ln -s v1 now; echo 1 > now/new; ln -sfn v2 now; echo 2 > now/y; cat v1/y",
            changed("file v1/y"),
        )
        .setup(both(versions(), file("v1/y", "old")))
        .change(both(both(remove("v1/new"), remove("v2/y")), both(remove("now"), file("v1/y", "new"))))
        .leaves(),
        sh(
            "a directory that could not be put in place of another",
            "mkdir t; mv -T t s 2>/dev/null; cat s/a; rmdir t",
            changed("file s/a"),
        )
        .setup(dir())
        .change(file("s/a", "new")),
        odd("openat2 with a root of its own", &["openat2-rule", "{d}/s", "/a", "16", "0"], gap("openat2 with a root"))
            .setup(dir()),
        odd("openat2 that refuses links on the way", &["openat2-rule", "{d}", "s/a", "4", "0"], changed("link s"))
            .setup(both(dir(), file("t/a", "old")))
            .change(|d| {
                fs::rename(d.join("s"), d.join("u")).unwrap();
                symlink("t", d.join("s")).unwrap();
            }),
        odd("openat2 that makes a file for a group", &["openat2-rule", "{d}", "t", "0", "436"], Want::Same)
            .change(remove("t"))
            .leaves(),
    ]
}

//! Starts of a program that the kernel refuses. What the work did instead rests on why: the right to run the file, the way to
//! it, what its first line or its header names, or its format. Where `PATH` leads on to another place, only the refused start
//! says that the first one counts.

use super::rights::{RUN, fresh};
use super::{Form, Must, mode, odd, program, sh};
use std::fs;
use std::path::Path;

const OLD: &str = "#!/bin/sh\necho old";
const NEW: &str = "#!/bin/sh\necho new";
/// The loader that the C library names in a program's header.
#[cfg(target_arch = "x86_64")]
const LOADER: &str = "/lib64/ld-linux-x86-64.so.2";
#[cfg(target_arch = "aarch64")]
const LOADER: &str = "/lib/ld-linux-aarch64.so.1";

/// A program that the C library linked, with another loader in its header.
fn with_loader(d: &Path, at: &str, loader: &str) {
    let mut bytes = fs::read("/usr/bin/true").unwrap();
    let known = [LOADER.as_bytes(), b"\0"].concat();
    let place = bytes.windows(known.len()).position(|part| part == known.as_slice()).expect("a loader in the header");
    assert!(loader.len() < known.len(), "{loader} is longer than the one that is there");
    bytes[place..place + known.len()].fill(0);
    bytes[place..place + loader.len()].copy_from_slice(loader.as_bytes());
    fs::copy("/usr/bin/true", d.join(at)).unwrap();
    // It is run by a later process, and nobody has it open to write by then.
    fs::write(d.join(at), bytes).unwrap();
}

/// Every form. Those that take a right away show something only where the rights of a file bind the user.
pub fn forms() -> Vec<Form> {
    let run = |what: &str| Must::Run(what.to_owned());
    let start = |name, at: &str, must| odd(name, &["exec", at], must).ready(fresh);
    // `s` holds a program too, and `one` and `two` are places of `PATH` with a program of the same name.
    let below = |to: u32| {
        move |d: &Path| {
            fresh(d);
            program(&d.join("s/tool"), OLD);
            mode(d, "s", to);
        }
    };
    let places = |first: fn(&Path)| {
        move |d: &Path| {
            fresh(d);
            for (dir, text) in [("one", NEW), ("two", OLD)] {
                fs::create_dir(d.join(dir)).unwrap();
                program(&d.join(dir).join("tool"), text);
            }
            first(d);
        }
    };
    let by_path = |name, must| {
        let search = "PATH={d}/one:{d}/two";
        let mut form = odd(name, &[], must);
        form.command = ["/usr/bin/env", search, "tool"].map(str::to_owned).to_vec();
        form.change(places(|_| ()))
    };
    // The header has little room for a path, so one names the directory of the form by the process, and the other not at all.
    let linked = |loader: &'static str| {
        move |d: &Path| {
            fresh(d);
            with_loader(d, "linked", loader);
        }
    };
    let with_its_loader = move |loader: &'static str| {
        move |d: &Path| {
            linked(loader)(d);
            fs::copy(LOADER, d.join("loads")).unwrap();
        }
    };
    let scripts = |line: &'static str, is_there: bool| {
        move |d: &Path| {
            fresh(d);
            program(&d.join("script"), line);
            if is_there {
                program(&d.join("means"), NEW);
            }
        }
    };
    vec![
        start("a program with no right to run", "{d}/tool", run("whether it may run tool"))
            .ready(|d| {
                fresh(d);
                mode(d, "tool", RUN.1);
            })
            .change(fresh)
            .in_place(|d| mode(d, "tool", RUN.0)),
        start("a program behind a directory that nobody gets through", "{d}/s/tool", run("whether it may run s"))
            .ready(below(RUN.1))
            .change(below(RUN.0))
            .in_place(|d| mode(d, "s", RUN.0)),
        start("a program that is not there", "{d}/none", run("file none: was nothing")).change(|d| {
            fresh(d);
            program(&d.join("none"), NEW);
        }),
        start("a script whose interpreter is not there", "{d}/script", run("file means: was nothing"))
            .ready(|d| {
                fresh(d);
                program(&d.join("script"), &format!("#!{}/means\n", d.display()));
            })
            .change(|d| {
                fresh(d);
                program(&d.join("script"), &format!("#!{}/means\n", d.display()));
                program(&d.join("means"), NEW);
            }),
        start("a script whose interpreter may not be run", "{d}/script", run("whether it may run tool"))
            .ready(|d| {
                fresh(d);
                program(&d.join("script"), &format!("#!{}/tool\n", d.display()));
                mode(d, "tool", RUN.1);
            })
            .change(|d| {
                fresh(d);
                program(&d.join("script"), &format!("#!{}/tool\n", d.display()));
            }),
        start("a script whose interpreter is named from its directory", "{d}/script", run("file means: was nothing"))
            .ready(scripts("#!means\n", false))
            .change(scripts("#!means\n", true)),
        start("a script whose first line names no interpreter", "{d}/script", run("file script"))
            .ready(scripts("#! \necho old\n", false))
            .change(scripts("#!/bin/sh\necho old\n", false)),
        start("a program whose loader is not there", "{d}/linked", run("file loads: was nothing"))
            .ready(linked("/proc/self/cwd/loads"))
            .change(with_its_loader("/proc/self/cwd/loads")),
        start("a program whose loader is named from its directory", "{d}/linked", run("file loads: was nothing"))
            .ready(linked("loads"))
            .change(with_its_loader("loads")),
        // The settings of the kernel can name an interpreter for each format, so the content alone does not say it.
        start(
            "a file of no format that the kernel knows",
            "{d}/words",
            Must::RunAlways("a format that only the kernel's own settings explain".to_owned()),
        )
        .ready(|d| {
            fresh(d);
            program(&d.join("words"), "echo old");
        }),
        by_path(
            "refused in the first place of PATH for a right, and found in the next",
            run("whether it may run one/tool"),
        )
        .ready(places(|d| mode(d, "one/tool", RUN.1)))
        .in_place(|d| mode(d, "one/tool", RUN.0)),
        by_path("the first place of PATH is shut", run("whether it may run one"))
            .ready(places(|d| mode(d, "one", RUN.1)))
            .in_place(|d| mode(d, "one", RUN.0)),
        by_path("the interpreter of the one in the first place of PATH is not there", run("file means: was nothing"))
            .ready(places(|d| program(&d.join("one/tool"), &format!("#!{}/means\n", d.display()))))
            .change(places(|d| {
                program(&d.join("one/tool"), &format!("#!{}/means\n", d.display()));
                program(&d.join("means"), NEW);
            })),
        sh("a program that a shell may not run", "./tool || echo refused", run("whether it may run tool"))
            .ready(|d| {
                fresh(d);
                mode(d, "tool", RUN.1);
            })
            .change(fresh)
            .in_place(|d| mode(d, "tool", RUN.0)),
    ]
}

//! What a program learns from other processes and from the machine, by calls that look as if they brought nothing in.

use super::{Case, both, case, changed, file, gap, has, hold, link, odd, remove, serve, sh};
use crate::Want;
use std::fs;
use std::os::unix::net::UnixListener;

/// What the record says where the work asks for the priority of a process that is not its own, which is never kept.
const PRIORITY: &str = "process: it asks for the priority of another process";

/// The question where it asks for its own.
const NICE: &str = r#"{"host":"nice"}"#;

/// Reads twice what tells how it is at this moment, with other numbers each time.
const OF_THE_MOMENT: &str = "for n in 1 2; do for one in meminfo cpuinfo stat uptime loadavg vmstat diskstats interrupts \
    softirqs pressure/cpu; do cat /proc/$one > /dev/null 2>&1; done; \
    cat /sys/fs/cgroup/memory.current /sys/fs/cgroup/cpu.stat > /dev/null 2>&1; sleep 0.1; done; true";

/// Another process has a lock on `l`.
fn held(d: &std::path::Path) {
    let lock = fs::File::create(d.join("l")).unwrap();
    lock.lock().unwrap();
    hold(d, lock);
}

/// The number of SIGALRM.
const ALARM: &str = "14";

/// The number of a process that has ended, and that nobody else has.
fn dead() -> String {
    let mut child = std::process::Command::new("/usr/bin/true").spawn().unwrap();
    child.wait().unwrap();
    child.id().to_string()
}

pub fn cases() -> Vec<Case> {
    let me = std::process::id().to_string();
    let name = format!("observer-{me}");
    let port = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let taken = port.local_addr().unwrap().to_string();
    hold("".as_ref(), port);
    let shared = shared_listener();
    let mut all = vec![
        // Locks.
        sh("a wait for a lock that a timer ends", "flock -w 0.2 l true || echo late", gap("lock: l")).setup(held),
        odd("who has a lock", &["getlk", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        odd("whether anybody has a file open", &["lease", "{d}/l"], gap("lock: l")).setup(file("l", "")),
        // Servers.
        odd(
            "a path that a stranger serves already, then a call",
            &["unix-or-call", "{d}/sock"],
            gap("network: unix sock"),
        )
        .setup(serve),
        odd("the same without a file", &["abstract-or-call", &name], gap("network: unix @")).setup({
            let name = name.clone();
            move |_| {
                use std::os::linux::net::SocketAddrExt;
                let at = std::os::unix::net::SocketAddr::from_abstract_name(&name).unwrap();
                // The second way to watch finds it there already.
                if let Ok(server) = UnixListener::bind_addr(&at) {
                    std::thread::spawn(move || while server.accept().is_ok() {});
                }
            }
        }),
        sh(
            "a call to a server whose socket it only gave a mode",
            &format!("chmod 700 sock; {} unix sock", *super::ODD),
            gap("network: unix sock"),
        )
        .setup(serve),
        sh(
            "a call through a link of its own",
            &format!("ln -s sock mine; {} unix mine", *super::ODD),
            gap("network: unix mine"),
        )
        .setup(serve),
        odd("a call by an open directory", &["unix-by-fd", "{d}", "sock"], gap("network: unix sock")).setup(serve),
        odd("a port that somebody else has", &["bind", &taken], gap("network: ")),
        odd("a port that a stranger shares with it", &["tcp-shared", &shared], gap(&format!("network: {shared}"))),
        // Other processes.
        odd("the group of another process", &["probe", "getpgid", &me], gap("process: it asks for a process")),
        odd("the session of another process", &["probe", "getsid", &me], gap("process: it asks for a process")),
        odd("the priority of another process", &["probe", "getpriority", &me], gap(PRIORITY)),
        odd("the limits of another process", &["probe", "prlimit", &me], gap("process: it asks for a process")),
        odd("the scheduling of another process", &["probe", "sched_getparam", &me], gap(PRIORITY)),
        odd(
            "the processors of another process",
            &["probe", "sched_getaffinity", &me],
            gap("process: it asks for a process"),
        ),
        odd("the rights of another process", &["probe", "capget", &me], gap("process: it asks for a process")),
        odd("whether another thread lives", &["probe", "tkill", &me], gap("process: it asks for a process")),
        odd("whether another group lives", &["probe", "killpg", &me], gap("process: it asks for a process")),
        odd("the same of itself and of its child", &["probe-own"], Want::Same),
        // Its own child has the priority of who started it, or the one that the work gave it.
        has(
            sh(
                "the priority of its own child",
                &format!("sleep 5 & {} probe getpriority $!; kill $!", *super::ODD),
                Want::Same,
            ),
            NICE,
        ),
        has(
            sh(
                "the priority of its own child in /proc",
                "sleep 5 & cat /proc/$!/stat > /dev/null; kill $!",
                Want::Same,
            ),
            NICE,
        ),
        odd(
            "the priority of its group",
            &["own-priority", "group"],
            gap("process: it asks for the priority of a group"),
        ),
        sh("a process that has ended", &format!("test -d /proc/{} || echo gone", dead()), Want::Same),
        sh("what the client was given", "cat /proc/$PPID/environ | wc -c", gap("process: it reads environ")),
        // `/proc` by another way.
        sh(
            "a file by a link to its own directory",
            "cd s; cat ../l/a",
            gap("it leads through /proc/self by another way"),
        )
        .setup(both(file("s/a", "old"), link("l", "/proc/self/cwd"))),
        // The same where the link is the unit's own: the recorder is another process, with another directory.
        sh(
            "a file by a link that it made to its own directory",
            "ln -s /proc/self/cwd l; cd s; cat ../l/a; rm ../l",
            changed("file s/a"),
        )
        .setup(file("s/a", "old"))
        .change(file("s/a", "new")),
        sh(
            "its own child by a link that it made",
            "sleep 5 & ln -s /proc/$! l; cat l/task/$!/children > /dev/null; ls l/task > /dev/null; test -d l; \
             kill $!; wait; test -d l; rm l",
            Want::Same,
        ),
        has(
            sh(
                "the priority of its own child by a link that it made",
                "sleep 5 & ln -s /proc/$! l; cat l/stat > /dev/null; kill $!; rm l",
                Want::Same,
            ),
            NICE,
        ),
        sh(
            "what the client was given, by a link that it made",
            "ln -s /proc/$PPID l; cat l/environ | wc -c; rm l",
            gap("process: it reads environ"),
        ),
        // What it does by such a link happens in its own directory, and the file `b` beside the link stays an input.
        sh(
            "a write by a link that it made to its own directory",
            "ln -s /proc/self/cwd l; cd s; echo mine > ../l/b; cat ../b; rm b ../l",
            changed("file s/../b"),
        )
        .setup(both(file("b", "old"), file("s/a", "old")))
        .change(file("b", "new")),
        sh(
            "a write by such a link, and the file taken away by it",
            "ln -s /proc/self/cwd l; cd s; echo mine > ../l/b; cat ../b; rm ../l/b ../l",
            changed("file s/../b"),
        )
        .setup(both(file("b", "old"), file("s/a", "old")))
        .change(file("b", "new")),
        sh(
            "a directory made by such a link",
            "ln -s /proc/self/cwd l; cd s; mkdir ../l/b; ls ../l/b; rmdir ../l/b; cat ../b; rm ../l",
            changed("file s/../b"),
        )
        .setup(both(file("b", "old"), file("s/a", "old")))
        .change(file("b", "new")),
        sh(
            "a write by a link that it made to a file there",
            "ln -s /proc/self/cwd/b l; cd s; echo mine > ../l; cat ../b; rm b ../l",
            changed("file s/../b"),
        )
        .setup(both(file("b", "old"), file("s/a", "old")))
        .change(file("b", "new")),
        sh(
            "its own output by a link that it made",
            "ln -s /proc/self/fd/1 l; echo mine > l | cat; cat b; rm l",
            changed("file b"),
        )
        .setup(file("b", "old"))
        .change(file("b", "new")),
        sh(
            "a file by such a link, and it made one of that name beside the link",
            "echo mine > b; ln -s /proc/self/cwd l; cd s; cat ../l/b; rm ../b ../l",
            changed("file s/b"),
        )
        .setup(file("s/b", "old"))
        .change(file("s/b", "new")),
        sh(
            "a file by a link that it made to one that was there",
            "ln -s l m; cd s; cat ../m/a; rm ../m",
            changed("file s/a"),
        )
        .setup(both(file("s/a", "old"), link("l", "/proc/self/cwd")))
        .change(file("s/a", "new")),
        sh(
            "a file by a link that was there, and it made one of that name beside the link",
            "echo mine > b; cd s; cat ../l/b; rm ../b",
            gap("it leads through /proc/self by another way"),
        )
        .setup(both(file("s/b", "old"), link("l", "/proc/self/cwd"))),
        // The time there goes on once in a hundredth of a second, so the work takes longer than that.
        sh("a file of the kernel through a link", "cat up; sleep 0.1", gap("moved: up"))
            .setup(link("up", "/proc/uptime")),
        sh("what the machine does now", OF_THE_MOMENT, Want::Same),
        has(sh("the memory in a file", "cat /proc/meminfo", Want::Same), r#"{"host":"memory"}"#),
        has(sh("the processors in a file", "cat /proc/cpuinfo", Want::Same), r#"{"host":"processors"}"#),
        has(sh("the work of the processors", "cat /proc/stat", Want::Same), r#"{"host":"processors"}"#),
        // What a path says by its form.
        sh("a link with a slash after it", "stat -c %F l/", changed("file l"))
            .setup(both(file("s/a", "old"), link("l", "s")))
            .change(|d| {
                fs::remove_dir_all(d.join("s")).unwrap();
                fs::write(d.join("s"), "").unwrap();
            }),
        // A signal that ends a call.
        odd("a signal at a call", &["ended", "0", ALARM], Want::Same),
        odd("a signal at the last call", &["ended", "0", ALARM, "exit_group"], Want::Same),
        odd("a signal at the last call of a thread", &["ended", "0", ALARM, "exit"], Want::Same),
        odd("a signal after which the kernel makes the call again", &["ended", "restart", ALARM], Want::Same),
        odd(
            "the same below a program that has a handler and waits",
            &["waits", *super::ODD, "ended", "restart", ALARM, "later"],
            Want::Same,
        )
        .only_by("notify"),
        sh("the same below a shell", &format!("{} ended restart {ALARM} later; echo", *super::ODD), Want::Same)
            .only_by("notify"),
        // What a program is born with.
        sh("a pipe that nobody reads any more", "yes 2> said | head -n 1 > first; cat said", Want::Same)
            .change(both(remove("said"), remove("first")))
            .leaves(),
        sh("a FIFO that is run as a program", "mkfifo p 2>/dev/null; chmod 755 p; ./p 2>/dev/null; rm p", Want::Same),
        case("walking a tree", &["/usr/bin/find", "{d}/s"], changed("names in s"))
            .setup(file("s/a", "old"))
            .change(file("s/b", "")),
    ];
    // Each way into `/proc` by a link that it made, alone and with a file of its own beside the link, of the name behind it.
    let ways = [
        "ln -s /proc/self/cwd l; cd s; cat ../l/b; cd ..",
        "ln -s /proc/thread-self/cwd l; cd s; cat ../l/b; cd ..",
        "ln -s /proc/self/task l; cd s; read x < ../l/$$/cwd/b; echo $x; cd ..",
        "ln -s /proc/self/root l; cat l$PWD/s/b",
        "ln -s /proc/self/fd/7 l; exec 7< s; cat l/b",
        "ln -s /proc/self/fd/7 l; exec 7< s/b; cat l",
        "ln -s /dev/fd/7 l; exec 7< s; cat l/b",
        "ln -s /dev/fd/7 l; exec 7< s/b; cat l",
        "ln -s /dev/fd l; exec 7< s; cat l/7/b",
        "ln -s /dev/stdin l; cat l < s/b",
    ];
    for way in ways {
        for (own, name) in
            [("", "a link that it made"), ("echo mine > b; ", "a link that it made, beside a file of its own")]
        {
            let line = format!("{own}{way}; rm -f b l");
            all.push(sh(name, &line, changed("file s/b")).setup(file("s/b", "old")).change(file("s/b", "new")));
        }
    }
    let list = sh(
        "the names by a link that it made",
        "ln -s /proc/self/fd/7 l; exec 7< s; ls l/; rm l",
        changed("names in s"),
    );
    all.push(list.setup(file("s/a", "old")).change(file("s/b", "")));
    let others = "ln -s /proc/$$/cwd l; cd s; cat ../l/b; rm ../l";
    let others = sh("a link that it made to the directory of another process", others, gap("can change what"));
    all.push(others.setup(file("s/b", "old")));
    // The same where a call goes on by the link at the end of its path, and more is asked than what is there.
    let odd_by = |name: &'static str, to: &str, how: &str, want: Want| {
        let line = format!("ln -s /proc/self/cwd/{to} l; cd s; {} {how}; cd ..; rm l", *super::ODD);
        sh(name, &line, want).setup(file("s/f", "old"))
    };
    all.push(odd_by("a server by a link that it made", "../sock", "unix ../l", gap("network: unix")).setup(|d| {
        fs::create_dir(d.join("s")).unwrap();
        serve(d);
    }));
    all.push(odd_by("the free space by a link that it made", "f", "statfs ../l", gap("how much space is free")));
    all.push(odd_by("an attribute by a link that it made", "f", "xattr ../l", gap("attribute: ")).setup(|d| {
        file("s/f", "old")(d);
        let set =
            std::process::Command::new(*super::ODD).args(["raw", "setxattr"]).arg(d.join("s/f")).output().unwrap();
        assert!(set.status.success(), "{set:?}");
    }));
    let rights = "ln -s /proc/self/cwd/g l; cd s; echo mine > g; chmod 600 ../l; touch -d @1 ../l; rm g ../l";
    all.push(sh("the mode and the times of its own file by such a link", rights, Want::Same).setup(file("s/f", "old")));
    let script = "ln -s /proc/self/root/bin/sh l; echo \"#!$PWD/l\" > x; echo 'cat s/b' >> x; chmod 755 x; ./x; rm x l";
    let script = sh("a script that names such a link", script, changed("file s/b"));
    all.push(script.setup(file("s/b", "old")).change(file("s/b", "new")));
    // A program with a second thread changes no other one's directory.
    let threads = "{odd} thread s/f > /dev/null; ln -s /proc/self/cwd l; cd s; cat ../l/b; rm ../l";
    let threads = sh(
        "such a link after a program with a second thread",
        &threads.replace("{odd}", *super::ODD),
        changed("file s/b"),
    );
    all.push(threads.setup(both(file("s/b", "old"), file("s/f", "old"))).change(file("s/b", "new")));
    // Somebody else changes where that link leads, also between the look of the recorder and the call. Both places are asked for.
    for who in ["thread", "process"] {
        for place in ["s/b", "t/b"] {
            let line = odd(
                "a link that it made to what changes",
                &["beside", who, "{d}/s", "{d}/t", "b", "9"],
                changed(&format!("file {place}")),
            );
            all.push(line.setup(both(file("s/b", "old"), file("t/b", "other"))).change(file(place, "new")));
        }
    }
    let probes = ["sched_rr_get_interval", "tgkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo"];
    for call in probes {
        all.push(odd("another process by one more call", &["probe", call, &me], gap("process: it asks for a process")));
    }
    for call in ["ioprio_get", "sched_getattr", "sched_getscheduler"] {
        all.push(odd("the priority of another process by one more call", &["probe", call, &me], gap(PRIORITY)));
    }
    // A process starts with the client's priority, so its own is a fact of the machine, by each way to ask for it or to set it.
    let ways = [
        "getpriority",
        "nice",
        "sched_getattr",
        "sched_getparam",
        "sched_getscheduler",
        "ioprio_get",
        "setpriority",
        "sched_setparam",
        "sched_setscheduler",
        "sched_setattr",
    ];
    for way in ways {
        all.push(has(odd("its own priority", &["own-priority", way], Want::Same), NICE));
    }
    for line in ["cat /proc/self/stat > /dev/null", "cat /proc/self/sched > /dev/null 2>&1; true"] {
        all.push(has(sh("its own priority in /proc", line, Want::Same), NICE));
    }
    for call in ["kill", "tkill", "tgkill", "rt_sigqueueinfo", "rt_tgsigqueueinfo", "pidfd_send_signal"] {
        all.push(odd("a signal of a fault that is sent", &["sends", call], gap("signal: signal 11 was sent")));
    }
    all.push(sh("a program that ends itself so", "sh -c 'kill -SEGV $$'; echo $?", Want::Same));
    for call in ["alarm", "setitimer"] {
        let wait = odd("a wait for a lock with a timer", &["timed-lock", call, "{d}/l"], gap("lock: l"));
        all.push(wait.setup(file("l", "")));
    }
    for fact in ["hostname", "identity", "limits", "terminal"] {
        let what: &'static str = match fact {
            "hostname" => r#"{"host":"hostname"}"#,
            "identity" => "capabilities ",
            "limits" => r#"{"host":"limits"}"#,
            _ => r#"{"host":"terminal"}"#,
        };
        all.push(has(odd("a fact of the machine or of the process, whole", &["uname"], Want::Same), what));
    }
    all
}

/// A server that shares its port with whoever else asks for that.
fn shared_listener() -> String {
    use std::os::fd::{FromRawFd, OwnedFd};
    unsafe {
        let socket = libc::socket(libc::AF_INET, libc::SOCK_STREAM | libc::SOCK_CLOEXEC, 0);
        let one = 1;
        libc::setsockopt(socket, libc::SOL_SOCKET, libc::SO_REUSEPORT, (&raw const one).cast(), 4);
        let mut at: libc::sockaddr_in = std::mem::zeroed();
        at.sin_family = libc::AF_INET as _;
        at.sin_addr.s_addr = u32::from(std::net::Ipv4Addr::LOCALHOST).to_be();
        let size = size_of::<libc::sockaddr_in>() as libc::socklen_t;
        assert_eq!(libc::bind(socket, (&raw const at).cast(), size), 0);
        assert_eq!(libc::listen(socket, 8), 0);
        let server = std::net::TcpListener::from(OwnedFd::from_raw_fd(socket));
        let address = server.local_addr().unwrap().to_string();
        // It takes each call: with its queue full, the next one would wait.
        std::thread::spawn(move || while server.accept().is_ok() {});
        address
    }
}

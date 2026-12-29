//! What a program learns from other processes and from the machine, by calls that look as if they brought nothing in.

use super::{Case, both, case, changed, file, gap, has, hold, link, odd, remove, serve, sh};
use crate::Want;
use std::fs;
use std::os::unix::net::UnixListener;

/// What the record says where the work asks for the priority of another process, which is never kept.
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

/// The ways in which a signal can come to a process, so that it can end a call there.
pub const HEARD: [&str; 14] = [
    "kill",
    "tgkill",
    "rt_sigqueueinfo",
    "pidfd_send_signal",
    "setitimer",
    "ready",
    "ready-by-another",
    "child",
    "child-by-another",
    "child-by-clone3",
    "child-stops",
    "child-is-traced",
    "parent-ends",
    "terminal",
];

pub fn hears(from: &str) -> Case {
    odd("a signal that comes in this way ended a call", &["hears", from], ended()).only_by("notify")
}

/// The number of SIGALRM.
const ALARM: &str = "14";

/// What the record says where a signal ended a call for good.
fn ended() -> Want {
    gap("signal: one ended a call")
}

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
            &format!("chmod 700 sock; {} unix sock", super::ODD),
            gap("network: unix sock"),
        )
        .setup(serve),
        sh(
            "a call through a link of its own",
            &format!("ln -s sock mine; {} unix mine", super::ODD),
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
        sh(
            "the priority of its own child",
            &format!("sleep 5 & {} probe getpriority $!; kill $!", super::ODD),
            gap(PRIORITY),
        ),
        sh("the priority of its own child in /proc", "sleep 5 & cat /proc/$!/stat > /dev/null; kill $!", gap(PRIORITY)),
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
        sh("a file of the kernel through a link", "cat up", gap("moved: up")).setup(link("up", "/proc/uptime")),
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
        odd("a signal that ended a call", &["ended", "0", ALARM], ended()).only_by("notify"),
        odd("a signal that ended the last call", &["ended", "0", ALARM, "exit_group"], ended()).only_by("notify"),
        odd("a signal that ended the last call of a thread", &["ended", "0", ALARM, "exit"], ended()).only_by("notify"),
        odd("a signal after which the call was made again", &["ended", "restart", ALARM], Want::Same).only_by("notify"),
        odd("a signal while a tracer watches", &["ended", "0", ALARM], Want::Same).only_by("trace"),
        odd(
            "the same below a program that has a handler and waits",
            &["waits", super::ODD, "ended", "restart", ALARM, "later"],
            Want::Same,
        )
        .only_by("notify"),
        sh("the same below a shell", &format!("{} ended restart {ALARM} later; echo", super::ODD), Want::Same)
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
    // SIGHUP, SIGINT, SIGTERM, and one that only programs use.
    for signal in ["1", "2", "15", "40"] {
        all.push(odd("another signal that ended a call", &["ended", "0", signal], ended()).only_by("notify"));
    }
    all.extend(HEARD.iter().map(|from| hears(from)));
    // Who only has a handler gets no gap for the calls that another one loses beside it. SIGINT, as each Python has one, and
    // SIGCHLD, as dash.
    for (signal, after) in [("2", ""), ("17", ""), ("17", "after")] {
        let looks = &["looks-beside", signal, after];
        all.push(odd("looks beside one that loses calls", looks, Want::Same).only_by("notify"));
    }
    let line = format!(
        "{} loses-until ended & at=0; while [ $at -lt 1500 ]; do [ -e a ]; at=$((at + 1)); done; : > ended; wait",
        super::ODD
    );
    all.push(sh("a shell that looks beside one that loses calls", &line, Want::Same).only_by("notify"));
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
        let mut len = size;
        libc::getsockname(socket, (&raw mut at).cast(), &raw mut len);
        hold("".as_ref(), OwnedFd::from_raw_fd(socket));
        format!("127.0.0.1:{}", u16::from_be(at.sin_port))
    }
}

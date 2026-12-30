//! Who would answer a connection on this machine, from the kernel's own table of sockets, or by a question over netlink
//! (`sock_diag`, [`asked`]) where that surely says the same.

use libc::{
    AF_INET, AF_INET6, AF_NETLINK, EADDRNOTAVAIL, EAGAIN, EIO, ENOENT, IP_BIND_ADDRESS_NO_PORT, IPPROTO_IP,
    IPPROTO_TCP, IPPROTO_UDP, MSG_DONTWAIT, MSG_TRUNC, NETLINK_SOCK_DIAG, NLM_F_DUMP, NLM_F_REQUEST, NLMSG_DONE,
    NLMSG_ERROR, SOCK_CLOEXEC, SOCK_DGRAM, SOCK_RAW, bind, c_int, in_addr, in6_addr, recv, send, setsockopt,
    sockaddr_in, sockaddr_in6, socket,
};
use std::collections::HashSet;
use std::fs::File;
use std::hash::Hash;
use std::io::Read;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};

/// Whether the machine has nothing to do with it that a socket can have this address: each one that has a network has it,
/// or it is no address of one machine.
pub fn is_everywhere(ip: IpAddr) -> bool {
    ip.is_unspecified() || ip.is_multicast() || matches!(ip, IpAddr::V4(ip) if ip.is_loopback() || ip.is_broadcast())
}

/// Whether the kernel lets a socket have this address now. It says so without a port, so nobody is kept from one meanwhile.
pub fn has_address(at: SocketAddr) -> Result<bool, i32> {
    let last = || std::io::Error::last_os_error().raw_os_error().unwrap_or(EIO);
    let one = unsafe { socket(if at.is_ipv4() { AF_INET } else { AF_INET6 }, SOCK_DGRAM | SOCK_CLOEXEC, 0) };
    if one < 0 {
        return Err(last());
    }
    let one = unsafe { OwnedFd::from_raw_fd(one) };
    let on: c_int = 1;
    unsafe { setsockopt(one.as_raw_fd(), IPPROTO_IP, IP_BIND_ADDRESS_NO_PORT, (&raw const on).cast(), 4) };
    let gave = match at {
        SocketAddr::V4(at) => {
            let mut to: sockaddr_in = unsafe { std::mem::zeroed() };
            to.sin_family = AF_INET as _;
            to.sin_addr = in_addr { s_addr: u32::from_ne_bytes(at.ip().octets()) };
            unsafe { bind(one.as_raw_fd(), (&raw const to).cast(), size_of_val(&to) as _) }
        }
        SocketAddr::V6(at) => {
            let mut to: sockaddr_in6 = unsafe { std::mem::zeroed() };
            to.sin6_family = AF_INET6 as _;
            to.sin6_addr = in6_addr { s6_addr: at.ip().octets() };
            to.sin6_scope_id = at.scope_id();
            unsafe { bind(one.as_raw_fd(), (&raw const to).cast(), size_of_val(&to) as _) }
        }
    };
    match if gave == 0 { 0 } else { last() } {
        0 => Ok(true),
        EADDRNOTAVAIL => Ok(false),
        error => Err(error),
    }
}

/// Whether what goes to this address stays on this machine.
pub fn is_here(at: SocketAddr) -> bool {
    let ip = at.ip();
    if ip.is_loopback() || ip.is_unspecified() {
        return true;
    }
    // Whoever joined a group answers, on any machine.
    if is_everywhere(ip) {
        return false;
    }
    // A machine can be set so that a socket may have any address there is.
    let any = format!("/proc/sys/net/ipv{}/ip_nonlocal_bind", if ip.is_ipv4() { 4 } else { 6 });
    let is_missing = |error: std::io::Error| error.kind() == std::io::ErrorKind::NotFound;
    has_address(at) == Ok(true) && std::fs::read_to_string(any).map_or_else(is_missing, |set| set.trim() == "0")
}

/// Where a connection to this address goes: one to the empty address goes to this machine.
pub fn end(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V4(ip) if ip.is_unspecified() => Ipv4Addr::LOCALHOST.into(),
        IpAddr::V6(ip) if ip.is_unspecified() => Ipv6Addr::LOCALHOST.into(),
        ip => ip,
    }
}

/// Whether a socket with the first address also has the second: `[::]` is every address, those of IPv4 too, and `0.0.0.0`
/// is each one of IPv4.
pub fn covers(one: IpAddr, other: IpAddr) -> bool {
    one == other || one.is_unspecified() && (one.is_ipv6() || other.is_ipv4())
}

/// Whether this is Linux itself. gVisor can not hold a call for somebody else.
static LISTENERS_FIRST: std::sync::LazyLock<bool> = std::sync::LazyLock::new(crate::notify::works);

/// Why there is no answer to the question who listens at an address.
pub fn why(error: i32) -> String {
    match error {
        EAGAIN => "the list of who listens changed at each look, so somebody can be missing in it".to_owned(),
        error => format!("error {error} at the question who listens there"),
    }
}

/// The question for the sockets of an address: [`listeners`] or [`holders`].
pub type Which = fn(&Path, bool, i32, SocketAddr) -> Result<Vec<u64>, i32>;

/// The kernel's numbers of the sockets that a connection to this address can reach: the one that
/// has the very address, else each one that takes any address. Empty where nobody listens.
/// `tables` is where the process that connects has the tables: its network may be one of its own. `is_ours` says that it is
/// surely the one of this thread.
pub fn listeners(tables: &Path, is_ours: bool, protocol: i32, to: SocketAddr) -> Result<Vec<u64>, i32> {
    let ip = end(to.ip());
    // An IPv6 socket for any address also takes IPv4 connections.
    let mut there = on_port(tables, is_ours, protocol, to.port(), ip.is_ipv4())?;
    there.retain(|one| one.takes_calls);
    // Several can share an address, and the kernel picks one of them for each call.
    let at = |is_it: &dyn Fn(IpAddr) -> bool| -> Vec<u64> {
        there.iter().filter(|one| is_it(one.address.ip())).map(|one| one.inode).collect()
    };
    let exact = at(&|other| other == ip);
    Ok(if exact.is_empty() { at(&|other| other.is_unspecified()) } else { exact })
}

/// The kernel's numbers of the sockets that keep this address from another one. Of TCP the kernel shows only those that
/// listen. `tables` and `is_ours` as for [`listeners`].
pub fn holders(tables: &Path, is_ours: bool, protocol: i32, at: SocketAddr) -> Result<Vec<u64>, i32> {
    let mut there = on_port(tables, is_ours, protocol, at.port(), true)?;
    let is_covered = |one: &Socket<SocketAddr>| covers(one.address.ip(), at.ip());
    there.retain(|one| is_covered(one) || covers(at.ip(), one.address.ip()));
    // Beside one that has a part of the address only, somebody else can have another part, and of TCP he need not be listed.
    if protocol == IPPROTO_TCP && !there.iter().any(is_covered) {
        there.clear();
    }
    Ok(there.iter().map(|one| one.inode).collect())
}

/// Whether the kernel surely has a port left where it is to pick one: this network has not half as many sockets as ports that
/// it picks from, so one is left also where many come before the call. All sockets count, whatever port they have, and the
/// closed connections that keep one for a while. A kernel that has no such counts passes for one with a port left. `tables`
/// as for [`listeners`].
pub fn has_ports(tables: &Path) -> Result<bool, i32> {
    let read = |path: &Path| match std::fs::read_to_string(path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        text => text.map(Some).map_err(|error| error.raw_os_error().unwrap_or(EIO)),
    };
    let Some(text) = read(&tables.join("sockstat"))? else { return Ok(true) };
    let count = |row: &str, name: &str| {
        let mut words = text.lines().find_map(|line| line.strip_prefix(row))?.split_ascii_whitespace();
        words.find(|word| *word == name)?;
        words.next()?.parse::<u32>().ok()
    };
    let there = count("sockets:", "used").zip(count("TCP:", "tw")).map(|(used, closed)| used + closed).ok_or(EIO)?;
    let range = read(Path::new("/proc/sys/net/ipv4/ip_local_port_range"))?.unwrap_or_default();
    let range: Vec<u32> = range.split_ascii_whitespace().filter_map(|port| port.parse().ok()).collect();
    Ok(range.len() != 2 || there < (range[1] + 1).saturating_sub(range[0]) / 2)
}

/// The sockets with this port. Those of IPv4 are left out where nobody asks for them.
fn on_port(
    tables: &Path,
    is_ours: bool,
    protocol: i32,
    port: u16,
    with_four: bool,
) -> Result<Vec<Socket<SocketAddr>>, i32> {
    let families = [AF_INET, AF_INET6].into_iter().skip(usize::from(!with_four));
    let is_known = is_ours && protocol == IPPROTO_TCP;
    let there = is_known.then(|| families.map(|family| asked(family, port)).collect::<Option<Vec<_>>>()).flatten();
    there.map_or_else(|| in_tables(tables, protocol, port, with_four), |there| Ok(there.concat()))
}

/// The same by the tables.
fn in_tables(tables: &Path, protocol: i32, port: u16, with_four: bool) -> Result<Vec<Socket<SocketAddr>>, i32> {
    let (four, six, waits) = match protocol {
        IPPROTO_TCP => ("tcp", "tcp6", 0x0a),
        IPPROTO_UDP => ("udp", "udp6", 0x07),
        _ => return Err(EIO),
    };
    let is_tcp = protocol == IPPROTO_TCP;
    let read = |row: &[u8]| {
        let row = String::from_utf8_lossy(row);
        let c: Vec<&str> = row.split_ascii_whitespace().collect();
        let state = c.get(3).and_then(|state| u8::from_str_radix(state, 16).ok());
        let inode = c.get(9).and_then(|inode| inode.parse().ok());
        let (Some(address), Some(state), Some(inode)) = (c.get(1).and_then(|a| address(a)), state, inode) else {
            return Err(EIO); // a table of another shape says nothing
        };
        Ok(match state == waits {
            // Linux gives the listeners first, and the open connections can be many. gVisor has no order.
            false if is_tcp && *LISTENERS_FIRST => Row::End,
            false if is_tcp => Row::Other,
            takes_calls => Row::Socket(Socket { inode, address, takes_calls }),
        })
    };
    // The rows of open connections cost a walk through all of the kernel's table, so one row at a time.
    let piece = if is_tcp && *LISTENERS_FIRST { 150 } else { ALL };
    let mut all = Vec::new();
    for table in [four, six].into_iter().skip(usize::from(!with_four)) {
        match sockets(|| Rows::open(&tables.join(table), piece), read) {
            Err(ENOENT) if table == six => {} // no IPv6 here
            there => all.extend(there?.into_iter().filter(|one| one.address.port() == port)),
        }
    }
    Ok(all)
}

/// The sockets of TCP that listen at this port, in the network of this thread, as the kernel lists them for a question about
/// these alone. The end of the listeners in a table costs a walk through the connections of the whole machine, and this does
/// not. `None` where the table has to say it.
///
/// It asks for a list. To a question for one socket, a kernel that does not know them says "no such socket", in the same words
/// as for a port that nobody has. A list of nobody is empty and ends without an error.
fn asked(family: c_int, port: u16) -> Option<Vec<Socket<SocketAddr>>> {
    /// A kernel that does not know the question looks for a module at each one.
    static IS_KNOWN: AtomicBool = AtomicBool::new(true);
    if !*LISTENERS_FIRST || !IS_KNOWN.load(Relaxed) {
        return None;
    }
    let one = unsafe { socket(AF_NETLINK, SOCK_RAW | SOCK_CLOEXEC, NETLINK_SOCK_DIAG) };
    if one < 0 {
        return None;
    }
    let one = unsafe { OwnedFd::from_raw_fd(one) };
    // struct nlmsghdr, then struct inet_diag_req_v2 with the family, the protocol, the states and the port alone.
    let mut question = [0_u8; 72];
    question[..4].copy_from_slice(&72_u32.to_ne_bytes());
    question[4..6].copy_from_slice(&ABOUT_SOCKETS.to_ne_bytes());
    question[6..8].copy_from_slice(&((NLM_F_REQUEST | NLM_F_DUMP) as u16).to_ne_bytes());
    (question[16], question[17]) = (family as u8, IPPROTO_TCP as u8);
    question[20..24].copy_from_slice(&(1_u32 << LISTENS).to_ne_bytes());
    question[24..26].copy_from_slice(&port.to_be_bytes());
    if unsafe { send(one.as_raw_fd(), question.as_ptr().cast(), question.len(), 0) } != 72 {
        return None;
    }
    // The kernel writes each message in the call that takes the one before it, so there is nothing to wait for.
    let next = |into: &mut [u8]| {
        let got = unsafe { recv(one.as_raw_fd(), into.as_mut_ptr().cast(), into.len(), MSG_DONTWAIT | MSG_TRUNC) };
        usize::try_from(got).map_err(|_| EAGAIN)
    };
    let said = listed(next, family, port);
    if said == Err(ENOENT) {
        IS_KNOWN.store(false, Relaxed);
    }
    said.ok()
}

const ABOUT_SOCKETS: u16 = 20; // SOCK_DIAG_BY_FAMILY
const LISTENS: u8 = 0x0a;
const IS_INTERRUPTED: u16 = 0x10; // NLM_F_DUMP_INTR

/// The listeners with this port that these messages of the kernel name, and `EAGAIN` where one can be missing.
///
/// The kernel goes through each part of its listeners once, and nobody can close or open one there meanwhile, but only while
/// the message has room. Where it goes on in another one, it can pass over a socket as in a table ([`sockets`]).
fn listed(
    mut next: impl FnMut(&mut [u8]) -> Result<usize, i32>,
    family: c_int,
    port: u16,
) -> Result<Vec<Socket<SocketAddr>>, i32> {
    // A message has 3.7 KiB at least (NLMSG_GOODSIZE), and what it says of one socket takes less than 512 bytes.
    const HAS_ROOM: usize = 3 << 10;
    let (mut there, mut is_first) = (Vec::new(), true);
    let mut text = vec![0_u8; 1 << 15];
    loop {
        let got = next(&mut text)?;
        let mut rest = text.get(..got).ok_or(EAGAIN)?;
        while let Some(head) = rest.first_chunk::<16>() {
            let length = u32::from_ne_bytes([head[0], head[1], head[2], head[3]]) as usize;
            let (kind, flags) = (u16::from_ne_bytes([head[4], head[5]]), u16::from_ne_bytes([head[6], head[7]]));
            let said = rest.get(16..length).ok_or(EIO)?;
            if flags & IS_INTERRUPTED != 0 {
                return Err(EAGAIN);
            }
            // The end of the list says too whether there was an error.
            if [NLMSG_DONE, NLMSG_ERROR].contains(&c_int::from(kind)) {
                let error = -i32::from_ne_bytes(*said.first_chunk().ok_or(EIO)?);
                let is_end = error == 0 && c_int::from(kind) == NLMSG_DONE;
                return if is_end { Ok(there) } else { Err(if error == 0 { EIO } else { error }) };
            }
            // struct inet_diag_msg: the family, the state, two bytes, the ports, the addresses and more, and at its end the
            // kernel's number.
            let row = said.first_chunk::<72>().filter(|_| kind == ABOUT_SOCKETS).ok_or(EIO)?;
            if (c_int::from(row[0]), row[1]) != (family, LISTENS) {
                return Err(EIO);
            }
            if !is_first || got > HAS_ROOM {
                return Err(EAGAIN);
            }
            let ip: IpAddr = if family == AF_INET {
                [row[8], row[9], row[10], row[11]].into()
            } else {
                <[u8; 16]>::try_from(&row[8..24]).map_err(|_| EIO)?.into()
            };
            let address = SocketAddr::new(ip.to_canonical(), u16::from_be_bytes([row[4], row[5]]));
            if address.port() == port {
                let inode = u32::from_ne_bytes([row[68], row[69], row[70], row[71]]).into();
                there.push(Socket { inode, address, takes_calls: true });
            }
            rest = rest.get(length.next_multiple_of(4)..).unwrap_or_default();
        }
        if got < 16 {
            return Err(EIO);
        }
        is_first = false;
    }
}

/// The kernel's numbers of the sockets that have this abstract Unix address, and whether each takes calls.
pub fn abstracts(tables: &Path, name: &[u8]) -> Result<Vec<(u64, bool)>, i32> {
    if name.contains(&b'\n') {
        return Err(EIO); // the table can not show it
    }
    // The kernel writes each zero byte of the name as `@`, the first of them too.
    let name: Vec<u8> = [0].iter().chain(name).map(|byte| if *byte == 0 { b'@' } else { *byte }).collect();
    let read = |row: &[u8]| {
        // Num: RefCount Protocol Flags Type St Inode Path. Spaces fill up the number of the inode, and a path can have some.
        let (mut words, mut rest) = ([&b""[..]; 7], row);
        for word in &mut words {
            rest = rest.trim_ascii_start();
            (*word, rest) = rest.split_at(rest.iter().position(|byte| *byte == b' ').unwrap_or(rest.len()));
        }
        // The rest of a name with a line's end in it is no row.
        let Some(inode) = std::str::from_utf8(words[6]).ok().and_then(|word| word.parse().ok()) else {
            return Ok(Row::Other);
        };
        let address = rest.strip_prefix(b" ").unwrap_or(rest).to_vec();
        Ok(Row::Socket(Socket { inode, address, takes_calls: words[3] == b"00010000" || words[4] == b"0002" }))
    };
    let there = sockets(|| Rows::open(&tables.join("unix"), ALL), read)?;
    Ok(there.into_iter().filter(|one| one.address == name).map(|one| (one.inode, one.takes_calls)).collect())
}

/// A socket as a table shows it.
#[derive(Clone, Debug, PartialEq, Eq)]
struct Socket<A> {
    /// The kernel's number for it.
    inode: u64,
    /// The address that it has.
    address: A,
    /// Whether it takes a call from everybody.
    takes_calls: bool,
}

impl<A: Clone> Socket<A> {
    /// What tells it from every other one, and from itself with another address.
    fn key(&self) -> (u64, A) {
        (self.inode, self.address.clone())
    }
}

/// What a row of a table is.
enum Row<A> {
    Socket(Socket<A>),
    Other,
    /// No socket comes any more that matters.
    End,
}

/// How often to look at a table that changes all the time.
const LOOKS: usize = 10;

/// The sockets of a table, and each one that stays open meanwhile is among them. `EAGAIN` where nobody can say so.
///
/// The kernel makes the text of a table anew at each read, and finds its place again by a count of the sockets that it has
/// shown: of the whole table (`udp_seq_start`), or of one part of it (`tcp_seek_last_pos`, `unix_from_bucket`). When one of
/// those has closed since, it passes over another one that stays. It promises nothing for a table that took several reads,
/// so a table counts only in one of two cases:
///
/// - The kernel gave all of it in one read. It then goes through each part once, and nobody can close or open one there
///   meanwhile.
/// - No socket is in it twice, and a second look still shows each of them. For the kernel passes over no more sockets than it
///   has shown. If one that it did not show was among those, then one that it did show was gone, and the second look lacks
///   that one. (Not where a socket stops to listen and listens again between the looks.)
fn sockets<F: Read, A: Clone + Eq + Hash>(
    open: impl Fn() -> Result<Rows<F>, i32>,
    read: impl Fn(&[u8]) -> Result<Row<A>, i32>,
) -> Result<Vec<Socket<A>>, i32> {
    let mut before: Vec<Socket<A>> = Vec::new();
    for _ in 0..LOOKS {
        let mut rows = open()?;
        let mut now = Vec::new();
        let mut unseen: HashSet<(u64, A)> = before.iter().map(Socket::key).collect();
        let is_twice = unseen.len() < before.len();
        rows.next()?.ok_or(EIO)?; // the heading
        while let Some(row) = rows.next()? {
            match read(&row)? {
                Row::Socket(one) => {
                    if unseen.remove(&one.key()) && unseen.is_empty() && !is_twice {
                        return Ok(before);
                    }
                    now.push(one);
                }
                Row::Other => {}
                Row::End => break,
            }
        }
        // Where it has shown none, it has passed over none.
        if rows.is_whole || now.is_empty() {
            return Ok(now);
        }
        before = now;
    }
    Err(EAGAIN)
}

/// More than the kernel gives in one read.
const ALL: usize = 1 << 16;

/// The rows of a table, read a piece at a time.
struct Rows<F> {
    file: F,
    /// How many bytes to ask for at once.
    piece: usize,
    text: Vec<u8>,
    /// Where the next row begins in the text.
    next: usize,
    /// The first read gave the whole table.
    is_whole: bool,
}

impl Rows<File> {
    fn open(at: &Path, piece: usize) -> Result<Self, i32> {
        File::open(at).map(|file| Rows::of(file, piece)).map_err(|error| error.raw_os_error().unwrap_or(EIO))
    }
}

impl<F: Read> Rows<F> {
    fn of(file: F, piece: usize) -> Self {
        Self { file, piece, text: Vec::new(), next: 0, is_whole: false }
    }

    fn next(&mut self) -> Result<Option<Vec<u8>>, i32> {
        loop {
            let rest = &self.text[self.next..];
            if let Some(length) = rest.iter().position(|byte| *byte == b'\n') {
                let row = rest[..length].to_vec();
                self.next += length + 1;
                return Ok(Some(row));
            }
            if self.is_whole {
                return Ok(None);
            }
            let had = self.text.len();
            self.text.resize(had + self.piece, 0);
            let got = self.file.read(&mut self.text[had..]).map_err(|error| error.raw_os_error().unwrap_or(EIO))?;
            self.text.truncate(had + got);
            if got == 0 {
                return Ok(None);
            }
            self.is_whole = had == 0 && got < self.piece && has_room(got);
        }
    }
}

/// Whether a read that gave so many bytes ended because no row was left. Linux stops also where the next row does not fit
/// into a page (`seq_read_iter`), and no row of these tables has more than 256 bytes. gVisor makes the whole table at once
/// and gives as much as was asked for, so there more than a page is no stop either.
fn has_room(got: usize) -> bool {
    static PAGE: std::sync::LazyLock<usize> =
        std::sync::LazyLock::new(|| usize::try_from(unsafe { libc::sysconf(libc::_SC_PAGESIZE) }).unwrap_or(4096));
    got < *PAGE - 256 || (got > *PAGE && !*LISTENERS_FIRST)
}

/// `0100007F:1F90`: the address in 32-bit words of this machine's order, then the port.
fn address(s: &str) -> Option<SocketAddr> {
    let (ip, port) = s.split_once(':')?;
    let words: Vec<[u8; 4]> = (0..ip.len() / 8)
        .map(|i| u32::from_str_radix(&ip[i * 8..i * 8 + 8], 16).ok().map(u32::to_ne_bytes))
        .collect::<Option<_>>()?;
    let ip: IpAddr = match words.len() {
        1 => words[0].into(),
        4 => <[u8; 16]>::try_from(words.concat()).ok()?.into(),
        _ => return None,
    };
    Some(SocketAddr::new(ip.to_canonical(), u16::from_str_radix(port, 16).ok()?))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::{Cell, RefCell};
    use std::net::{TcpListener, TcpStream, UdpSocket};

    fn inode(fd: i32) -> u64 {
        let l = std::fs::read_link(format!("/proc/self/fd/{fd}")).unwrap();
        l.to_str().unwrap()[8..].trim_end_matches(']').parse().unwrap()
    }

    #[test]
    fn finds_the_socket_that_would_answer() {
        let _alone = crate::mem::STARTS.lock();
        let any = TcpListener::bind("0.0.0.0:0").unwrap();
        let port = any.local_addr().unwrap().port();
        let to = SocketAddr::from(([127, 0, 0, 1], port));
        let mine = vec![inode(any.as_raw_fd())];
        // Where others come and go all the time there is no answer, so it asks again.
        let listeners = |p, a| {
            let mut asked = std::iter::repeat_with(|| super::listeners(Path::new("/proc/self/net"), false, p, a));
            asked.by_ref().take(1000).find(|found| *found != Err(EAGAIN)).unwrap_or(Err(EAGAIN))
        };
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine.clone()));
        // An open connection to it changes nothing.
        let _c = TcpStream::connect(to).unwrap();
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(mine));
        // The port of another protocol is another address.
        assert_eq!(listeners(IPPROTO_UDP, to), Ok(vec![]));
        let udp = UdpSocket::bind("127.0.0.1:0").unwrap();
        assert_eq!(listeners(IPPROTO_UDP, udp.local_addr().unwrap()), Ok(vec![inode(udp.as_raw_fd())]));
        drop(any);
        assert_eq!(listeners(IPPROTO_TCP, to), Ok(vec![]));
        // The very address wins over any address.
        let one = TcpListener::bind("127.0.0.1:0").unwrap();
        let at = one.local_addr().unwrap();
        assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(one.as_raw_fd())]));
        if let Ok(six) = TcpListener::bind("[::]:0") {
            let at = SocketAddr::from(([127, 0, 0, 1], six.local_addr().unwrap().port()));
            assert_eq!(listeners(IPPROTO_TCP, at), Ok(vec![inode(six.as_raw_fd())]));
        }
        let at = |ip: &str| SocketAddr::new(ip.parse().unwrap(), 1);
        assert!(is_here(at("127.0.0.1")) && !is_here(at("192.0.2.1")) && !is_here(at("2001:db8::1")));
        assert_eq!((has_address(at("127.0.0.1")), has_address(at("192.0.2.1"))), (Ok(true), Ok(false)));
    }

    /// A socket of this family and protocol that has the address, with these options set before, and listens where it is to.
    fn there(at: &str, protocol: c_int, options: &[(c_int, c_int, c_int)], listens: bool) -> Result<OwnedFd, i32> {
        let last = |done: c_int| match done {
            0.. => Ok(done),
            _ => Err(std::io::Error::last_os_error().raw_os_error().unwrap()),
        };
        let at: SocketAddr = at.parse().unwrap();
        let family = if at.is_ipv4() { AF_INET } else { AF_INET6 };
        unsafe {
            let one = OwnedFd::from_raw_fd(last(socket(family, libc::SOCK_STREAM | SOCK_CLOEXEC, protocol))?);
            for (level, name, value) in options {
                last(setsockopt(one.as_raw_fd(), *level, *name, (&raw const *value).cast(), 4))?;
            }
            let mut to: sockaddr_in6 = std::mem::zeroed();
            let length = match at {
                SocketAddr::V4(at) => {
                    let four = (&raw mut to).cast::<sockaddr_in>();
                    (*four).sin_family = AF_INET as _;
                    (*four).sin_port = at.port().to_be();
                    (*four).sin_addr.s_addr = u32::from_ne_bytes(at.ip().octets());
                    size_of::<sockaddr_in>()
                }
                SocketAddr::V6(at) => {
                    to.sin6_family = AF_INET6 as _;
                    to.sin6_port = at.port().to_be();
                    to.sin6_addr.s6_addr = at.ip().octets();
                    size_of::<sockaddr_in6>()
                }
            };
            last(bind(one.as_raw_fd(), (&raw const to).cast(), length as _))?;
            if listens {
                last(libc::listen(one.as_raw_fd(), 9))?;
            }
            Ok(one)
        }
    }

    /// The same sockets by both ways: the question to the kernel for the listeners alone, and the tables.
    #[test]
    fn a_question_for_the_listeners_says_what_the_table_says() {
        let _alone = crate::mem::STARTS.lock();
        // Past the capture of the tests, so that nobody takes a pass for an answer.
        let unknown = |what: &str| std::io::Write::write_all(&mut std::io::stderr(), what.as_bytes()).unwrap();
        if asked(AF_INET, 1).is_none() {
            return unknown("UNKNOWN: this kernel has no sock_diag, so nothing compares it with the tables\n");
        }
        let port = {
            let free = TcpListener::bind("127.0.0.1:0").unwrap();
            free.local_addr().unwrap().port()
        };
        let known = |mut all: Vec<Socket<SocketAddr>>| {
            all.sort_by_key(|one| (one.inode, one.address));
            all
        };
        // What both say of the port, in the network of this thread. There are no tables at the place given to the first one.
        let both = |what: &str| {
            let [with_four, without] = [true, false].map(|with_four| {
                let by_question = on_port(Path::new("/nowhere"), true, IPPROTO_TCP, port, with_four).map(known);
                let mut tables =
                    std::iter::repeat_with(|| in_tables(Path::new("/proc/self/net"), IPPROTO_TCP, port, with_four));
                let by_table = tables.by_ref().take(1000).find(|found| *found != Err(EAGAIN)).unwrap().map(known);
                assert_eq!(by_question, by_table, "{what}, IPv4 too: {with_four}");
                by_question.unwrap()
            });
            assert!(without.iter().all(|one| with_four.contains(one)), "{what}");
            with_four.iter().map(|one| one.inode).collect::<Vec<_>>()
        };
        let only_six = (libc::IPPROTO_IPV6, libc::IPV6_V6ONLY, 1);
        let with_four = (libc::IPPROTO_IPV6, libc::IPV6_V6ONLY, 0);
        let shared = (libc::SOL_SOCKET, libc::SO_REUSEPORT, 1);
        type One<'a> = (&'a str, c_int, &'a [(c_int, c_int, c_int)]);
        let cases: &[(&str, &[One])] = &[
            ("nobody", &[]),
            ("any address of IPv4", &[("0.0.0.0", 0, &[])]),
            ("one address", &[("127.0.0.1", 0, &[])]),
            ("two addresses", &[("127.0.0.1", 0, &[]), ("127.0.0.2", 0, &[])]),
            ("any address of IPv6, and IPv4 too", &[("[::]", 0, &[with_four])]),
            ("any address of IPv6 alone", &[("[::]", 0, &[only_six])]),
            ("any address of each by its own socket", &[("[::]", 0, &[only_six]), ("0.0.0.0", 0, &[])]),
            ("loopback of IPv6", &[("[::1]", 0, &[])]),
            ("an address of IPv4 as one of IPv6", &[("[::ffff:127.0.0.1]", 0, &[with_four])]),
            (
                "three that share it",
                &[("127.0.0.1", 0, &[shared]), ("127.0.0.1", 0, &[shared]), ("127.0.0.1", 0, &[shared])],
            ),
            (
                "three that share any address of IPv6",
                &[
                    ("[::]", 0, &[shared, with_four]),
                    ("[::]", 0, &[shared, with_four]),
                    ("[::]", 0, &[shared, with_four]),
                ],
            ),
            ("MPTCP", &[("0.0.0.0", 262, &[])]),
            ("MPTCP for both", &[("[::]", 262, &[with_four])]),
        ];
        let mut seen = 0;
        for (what, all) in cases {
            let held: Result<Vec<OwnedFd>, i32> = all
                .iter()
                .map(|(ip, protocol, options)| there(&format!("{ip}:{port}"), *protocol, options, true))
                .collect();
            let held = match held {
                Ok(held) => held,
                Err(error) => {
                    unknown(&format!("UNKNOWN: {what}: this machine has no such socket, error {error}\n"));
                    continue;
                }
            };
            let mut own: Vec<u64> = held.iter().map(|one| inode(one.as_raw_fd())).collect();
            own.sort_unstable();
            assert_eq!(both(what), own, "{what}");
            seen += 1;
        }
        assert!(seen > 6, "only {seen}");
        // Who comes and who goes is in the next answer: nothing is left of the one before.
        for time in 0..20 {
            let one =
                there(&format!("127.0.0.1:{port}"), 0, &[(libc::SOL_SOCKET, libc::SO_REUSEADDR, 1)], true).unwrap();
            assert_eq!(both("one that came"), vec![inode(one.as_raw_fd())], "time {time}");
            // Neither an open connection nor a socket that only has the port is one that listens.
            let _open = TcpStream::connect(("127.0.0.1", port)).unwrap();
            assert_eq!(both("one with a connection"), vec![inode(one.as_raw_fd())], "time {time}");
            drop(one);
            assert_eq!(both("one that went"), Vec::<u64>::new(), "time {time}");
        }
        let silent =
            there(&format!("127.0.0.1:{port}"), 0, &[(libc::SOL_SOCKET, libc::SO_REUSEADDR, 1)], false).unwrap();
        assert_eq!(both("one that does not listen"), Vec::<u64>::new());
        drop(silent);
        // More than one message can hold: the question gives no answer, and the tables do.
        let many: Vec<OwnedFd> =
            (0..60).map(|_| there(&format!("127.0.0.1:{port}"), 0, &[shared], true).unwrap()).collect();
        assert_eq!(on_port(Path::new("/nowhere"), true, IPPROTO_TCP, port, true), Err(ENOENT));
        let mut all = std::iter::repeat_with(|| on_port(Path::new("/proc/self/net"), true, IPPROTO_TCP, port, true));
        let all = all.by_ref().take(1000).find(|found| *found != Err(EAGAIN)).unwrap().unwrap();
        assert_eq!(all.len(), many.len());
        // A network that is not surely the one of this thread is a matter of its tables.
        assert_eq!(on_port(Path::new("/nowhere"), false, IPPROTO_TCP, port, true), Err(ENOENT));
    }

    /// A list that can lack somebody is no answer, and neither is one from a kernel that does not know the question.
    #[test]
    fn a_list_of_nobody_is_not_the_same_as_no_list() {
        const MORE: u16 = 2; // NLM_F_MULTI
        let message = |kind: u16, flags: u16, said: &[u8]| {
            let head =
                [&(16 + said.len() as u32).to_ne_bytes()[..], &kind.to_ne_bytes(), &flags.to_ne_bytes(), &[0; 8]];
            let mut message = [head.concat(), said.to_vec()].concat();
            message.resize(message.len().next_multiple_of(4), 0);
            message
        };
        let row = |inode: u32, state: u8, flags: u16| {
            let mut said = [0_u8; 72];
            (said[0], said[1]) = (AF_INET as u8, state);
            said[4..6].copy_from_slice(&80_u16.to_be_bytes());
            said[8..12].copy_from_slice(&[127, 0, 0, 1]);
            said[68..].copy_from_slice(&inode.to_ne_bytes());
            message(ABOUT_SOCKETS, MORE | flags, &said)
        };
        let end = |error: i32, flags: u16| message(NLMSG_DONE as u16, MORE | flags, &error.to_ne_bytes());
        let listed = |messages: Vec<Vec<u8>>| {
            let mut messages = messages.into_iter();
            let next = |into: &mut [u8]| {
                let one = messages.next().ok_or(EAGAIN)?;
                let fits = one.len().min(into.len());
                into[..fits].copy_from_slice(&one[..fits]);
                Ok(one.len())
            };
            super::listed(next, AF_INET, 80).map(|there| there.iter().map(|one| one.inode).collect::<Vec<_>>())
        };
        let many = |rows: u32| (0..rows).flat_map(|one| row(one, LISTENS, 0)).collect::<Vec<u8>>();
        for (what, messages, wants) in [
            ("nobody", vec![end(0, 0)], Ok(vec![])),
            ("two", vec![[row(7, LISTENS, 0), row(8, LISTENS, 0)].concat(), end(0, 0)], Ok(vec![7, 8])),
            (
                "two and the end at once",
                vec![[row(7, LISTENS, 0), row(8, LISTENS, 0), end(0, 0)].concat()],
                Ok(vec![7, 8]),
            ),
            ("no module, at the end", vec![end(-ENOENT, 0)], Err(ENOENT)),
            ("no module, by itself", vec![message(NLMSG_ERROR as u16, 0, &(-ENOENT).to_ne_bytes())], Err(ENOENT)),
            ("no error, by itself", vec![message(NLMSG_ERROR as u16, 0, &0_i32.to_ne_bytes())], Err(EIO)),
            ("an error after one", vec![row(7, LISTENS, 0), end(-EIO, 0)], Err(EIO)),
            ("no end", vec![row(7, LISTENS, 0)], Err(EAGAIN)),
            ("interrupted at one", vec![row(7, LISTENS, IS_INTERRUPTED), end(0, 0)], Err(EAGAIN)),
            ("interrupted at the end", vec![row(7, LISTENS, 0), end(0, IS_INTERRUPTED)], Err(EAGAIN)),
            ("more in a second message", vec![row(7, LISTENS, 0), row(8, LISTENS, 0), end(0, 0)], Err(EAGAIN)),
            ("a full message", vec![many(40), end(0, 0)], Err(EAGAIN)),
            ("more than fits", vec![many(400), end(0, 0)], Err(EAGAIN)),
            ("one that does not listen", vec![row(7, 1, 0), end(0, 0)], Err(EIO)),
            ("another kind", vec![message(3 << 4, 0, &[0; 72]), end(0, 0)], Err(EIO)),
            ("one cut off", vec![row(7, LISTENS, 0)[..60].to_vec(), end(0, 0)], Err(EIO)),
            ("nothing at all", vec![vec![]], Err(EIO)),
        ] {
            assert_eq!(listed(messages), wants, "{what}");
        }
    }

    #[test]
    fn few_sockets_are_a_port_left() {
        let tables = std::env::temp_dir().join(format!("observer-ports-{}", std::process::id()));
        std::fs::create_dir_all(&tables).unwrap();
        for (used, closed, is_sure) in [(9, 9, Ok(true)), (40000, 9, Ok(false)), (9, 40000, Ok(false))] {
            // `inuse` lacks a socket that has a port and nothing else, and `alloc` has those of each other network too.
            let text = format!(
                "sockets: used {used}\nTCP: inuse 4 orphan 0 tw {closed} alloc 40000 mem 1\nUDP: inuse 3 mem 2\n"
            );
            std::fs::write(tables.join("sockstat"), text).unwrap();
            assert_eq!(has_ports(&tables), is_sure, "{used} and {closed}");
        }
        std::fs::write(tables.join("sockstat"), "another shape").unwrap();
        assert_eq!(has_ports(&tables), Err(EIO));
        std::fs::remove_dir_all(&tables).unwrap();
        assert_eq!(has_ports(&tables), Ok(true));
    }

    /// A table as the kernel gives it. At each read it finds its place by the count of what it has shown, and it gives no
    /// more than a page. After each read `goes_on` lets others come and go.
    struct Table<'a> {
        there: &'a RefCell<Vec<u64>>,
        goes_on: &'a dyn Fn(&mut Vec<u64>),
        place: usize,
    }

    impl Read for Table<'_> {
        fn read(&mut self, into: &mut [u8]) -> std::io::Result<usize> {
            let mut got = 0;
            while got < into.len() && got + 128 < 4096 {
                let row = match self.place {
                    0 => "the heading".to_owned(),
                    place => match self.there.borrow().get(place - 1) {
                        Some(inode) => inode.to_string(),
                        None => break,
                    },
                };
                into[got..got + 128].copy_from_slice(format!("{row:127}\n").as_bytes());
                (got, self.place) = (got + 128, self.place + 1);
            }
            (self.goes_on)(&mut self.there.borrow_mut());
            Ok(got)
        }
    }

    #[test]
    fn one_that_stays_is_in_each_list_that_counts() {
        const STAYS: u64 = 1_000_000;
        let read = |row: &[u8]| {
            let inode = std::str::from_utf8(row).unwrap().trim().parse().unwrap();
            Ok(Row::Socket(Socket { inode, address: (), takes_calls: true }))
        };
        let (mut lists, mut without, mut first_lacks) = (0, 0, 0);
        for seed in 0..600_u64 {
            // The same numbers in each run.
            let state = Cell::new(seed * 2 + 1);
            let below = |end: usize| {
                state.set(state.get().wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1));
                usize::try_from(state.get() >> 33).unwrap() % end
            };
            let seldom = [1, 10, 100][below(3)];
            let piece = [128, ALL][below(2)];
            let mut all: Vec<u64> = (1..=1 + below(70) as u64).collect();
            all.insert(below(all.len() + 1), STAYS);
            let (there, new) = (RefCell::new(all), Cell::new(1000));
            let goes_on = |there: &mut Vec<u64>| {
                if below(seldom) == 0 {
                    let gone = below(there.len());
                    if there[gone] != STAYS {
                        there.remove(gone);
                    }
                    new.set(new.get() + 1);
                    there.insert(below(there.len() + 1), new.get());
                }
            };
            let open = || Ok(Rows::of(Table { there: &there, goes_on: &goes_on, place: 0 }, piece));
            // One look alone, to show that this table can lack the one that stays.
            let (mut rows, mut is_shown) = (open().unwrap(), false);
            rows.next().unwrap();
            while let Some(row) = rows.next().unwrap() {
                is_shown |= matches!(read(&row), Ok(Row::Socket(one)) if one.inode == STAYS);
            }
            first_lacks += usize::from(!is_shown);
            match sockets(open, read) {
                Ok(found) => {
                    let times = found.iter().filter(|one| one.inode == STAYS).count();
                    assert_eq!(times, 1, "seed {seed}, pieces of {piece}, a change at one read in {seldom}");
                    lists += 1;
                }
                Err(error) => {
                    assert_eq!(error, EAGAIN);
                    without += 1;
                }
            }
        }
        assert!(first_lacks > 20 && lists > 200 && without > 20, "{first_lacks} {lists} {without}");
    }
}

use super::{AtomicBool, Command, Mutex, Ordering, Process, Result, Spawned, Stdio, Write};

pub(in crate::terminal) fn spawn(mut cmd: Command, init: &[u8]) -> Result<Spawned> {
    use std::{
        fs::File,
        os::{
            fd::{AsRawFd, FromRawFd},
            unix::process::CommandExt,
        },
    };
    let mut master = -1;
    let mut slave = -1;
    // openpty initializes both descriptors or reports failure. Each successful
    // descriptor is immediately transferred to exactly one owning File.
    if unsafe {
        libc::openpty(
            &mut master,
            &mut slave,
            std::ptr::null_mut(),
            std::ptr::null_mut(),
            std::ptr::null_mut(),
        )
    } != 0
    {
        return Err(std::io::Error::last_os_error().to_string());
    }
    let master = unsafe { File::from_raw_fd(master) };
    let slave = unsafe { File::from_raw_fd(slave) };
    unsafe {
        for fd in [master.as_raw_fd(), slave.as_raw_fd()] {
            libc::fcntl(fd, libc::F_SETFD, libc::FD_CLOEXEC);
        }
        let mut settings = std::mem::zeroed();
        if libc::tcgetattr(slave.as_raw_fd(), &mut settings) != 0 {
            return Err(std::io::Error::last_os_error().to_string());
        }
        settings.c_lflag &= !(libc::ECHO | libc::ECHONL);
        if libc::tcsetattr(slave.as_raw_fd(), libc::TCSANOW, &settings) != 0 {
            return Err(std::io::Error::last_os_error().to_string());
        }
    }
    cmd.stdin(Stdio::from(slave.try_clone().map_err(|e| e.to_string())?))
        .stdout(Stdio::from(slave.try_clone().map_err(|e| e.to_string())?))
        .stderr(Stdio::from(slave));
    unsafe {
        cmd.pre_exec(|| {
            if libc::setsid() < 0 {
                return Err(std::io::Error::last_os_error());
            }
            if libc::ioctl(0, libc::TIOCSCTTY as _, 0) < 0 {
                return Err(std::io::Error::last_os_error());
            }
            for sig in [
                libc::SIGINT,
                libc::SIGQUIT,
                libc::SIGTERM,
                libc::SIGPIPE,
                libc::SIGTSTP,
                libc::SIGTTIN,
                libc::SIGTTOU,
            ] {
                libc::signal(sig, libc::SIG_DFL);
            }
            Ok(())
        });
    }
    let mut input = master.try_clone().map_err(|e| e.to_string())?;
    let output = master.try_clone().map_err(|e| e.to_string())?;
    let mut child = cmd.spawn().map_err(|e| e.to_string())?;
    if let Err(e) = input.write_all(init) {
        let _ = child.kill();
        let _ = child.wait();
        return Err(e.to_string());
    }
    // Nonblocking reads allow shutdown to drain the PTY without waiting forever
    // on a descriptor inherited by a background descendant.
    unsafe {
        let flags = libc::fcntl(master.as_raw_fd(), libc::F_GETFL);
        if flags < 0 || libc::fcntl(master.as_raw_fd(), libc::F_SETFL, flags | libc::O_NONBLOCK) < 0
        {
            let _ = child.kill();
            let _ = child.wait();
            return Err(std::io::Error::last_os_error().to_string());
        }
    }

    Ok(Spawned {
        process: Process {
            child: Mutex::new(child),
            input: Mutex::new(Some(Box::new(input))),
            pty: master,
            stopping: AtomicBool::new(false),
        },
        output: Box::new(output),
    })
}

impl Process {
    pub(in crate::terminal) fn control(&self, action: &str) -> Result<()> {
        use std::os::fd::AsRawFd;
        let fd = self.pty.as_raw_fd();
        unsafe {
            if action == "interrupt" {
                let group = libc::tcgetpgrp(fd);
                if group <= 0 || libc::kill(-group, libc::SIGINT) != 0 {
                    return Err(std::io::Error::last_os_error().to_string());
                }
                return Ok(());
            }
            let mut settings = std::mem::zeroed();
            if libc::tcgetattr(fd, &mut settings) != 0 {
                return Err(std::io::Error::last_os_error().to_string());
            }
            let eof = settings.c_cc[libc::VEOF];
            if settings.c_lflag & libc::ICANON == 0
                || libc::c_long::from(eof) == libc::fpathconf(fd, libc::_PC_VDISABLE)
            {
                return Err("EOF requires canonical terminal input".into());
            }
            self.write(&[eof])
        }
    }

    pub(in crate::terminal) fn stop(&self) {
        self.stopping.store(true, Ordering::SeqCst);
        let mut child = self.child.lock().unwrap();
        if !matches!(child.try_wait(), Ok(None)) {
            return;
        }
        use std::os::fd::AsRawFd;
        let pid = child.id() as i32;
        // Interactive jobs can occupy separate process groups. Include descendants
        // before killing the controlling shell, then signal its group as a fallback.
        if let Ok(out) = Command::new("ps").args(["-axo", "pid=,ppid="]).output() {
            let pairs: Vec<(i32, i32)> = String::from_utf8_lossy(&out.stdout)
                .lines()
                .filter_map(|l| {
                    let mut s = l.split_whitespace();
                    Some((s.next()?.parse().ok()?, s.next()?.parse().ok()?))
                })
                .collect();
            let mut children = vec![pid];
            let mut i = 0;
            while i < children.len() {
                let parent = children[i];
                for &(p, pp) in &pairs {
                    if pp == parent && p != pid && !children.contains(&p) {
                        children.push(p);
                    }
                }
                i += 1;
            }
            for p in children.into_iter().skip(1).rev() {
                unsafe {
                    libc::kill(p, libc::SIGKILL);
                }
            }
        }
        unsafe {
            let group = libc::tcgetpgrp(self.pty.as_raw_fd());
            if group > 0 {
                libc::kill(-group, libc::SIGKILL);
            }
            libc::kill(-pid, libc::SIGKILL);
        }
        let _ = child.kill();
    }
}

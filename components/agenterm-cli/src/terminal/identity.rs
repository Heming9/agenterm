pub fn hostname() -> String {
    #[cfg(unix)]
    {
        let mut buf = [0u8; 256];
        // The buffer is writable and gethostname receives its actual capacity.
        if unsafe { libc::gethostname(buf.as_mut_ptr().cast(), buf.len()) } == 0 {
            return String::from_utf8_lossy(
                &buf[..buf.iter().position(|b| *b == 0).unwrap_or(buf.len())],
            )
            .into();
        }
    }
    std::env::var("COMPUTERNAME").unwrap_or_else(|_| "unknown".into())
}
#[cfg(unix)]
pub fn username() -> String {
    let uid = unsafe { libc::geteuid() };
    let mut record = std::mem::MaybeUninit::<libc::passwd>::uninit();
    let mut buffer = [0u8; 16 * 1024];
    let mut found = std::ptr::null_mut();
    // On success, found points to the record and pw_name points into buffer.
    let status = unsafe {
        libc::getpwuid_r(
            uid,
            record.as_mut_ptr(),
            buffer.as_mut_ptr().cast(),
            buffer.len(),
            &mut found,
        )
    };
    if status == 0 && !found.is_null() {
        let name = unsafe { std::ffi::CStr::from_ptr((*found).pw_name) };
        return name.to_string_lossy().into_owned();
    }
    uid.to_string()
}
#[cfg(windows)]
pub fn username() -> String {
    use windows_sys::Win32::System::WindowsProgramming::GetUserNameW;

    // GetUserNameW requires space for up to 256 characters and a NUL.
    let mut buffer = [0u16; 257];
    let mut len = buffer.len() as u32;
    if unsafe { GetUserNameW(buffer.as_mut_ptr(), &mut len) } != 0 {
        return String::from_utf16_lossy(&buffer[..len.saturating_sub(1) as usize]);
    }
    std::env::var("USERNAME").unwrap_or_else(|_| "unknown".into())
}

/// Resolve Windows tools from the OS independently of a session's PATH/CWD.
#[cfg(windows)]
pub(crate) fn system_executable(name: &str) -> crate::protocol::Result<std::path::PathBuf> {
    use std::{ffi::OsString, os::windows::ffi::OsStringExt, path::PathBuf};
    use windows_sys::Win32::System::SystemInformation::GetSystemDirectoryW;
    let mut buffer = [0u16; 32768];
    // The destination holds the maximum Windows path, including the terminator.
    let size = unsafe { GetSystemDirectoryW(buffer.as_mut_ptr(), buffer.len() as u32) } as usize;
    if size == 0 || size >= buffer.len() {
        return Err("Windows system directory unavailable".into());
    }
    Ok(PathBuf::from(OsString::from_wide(&buffer[..size])).join(name))
}

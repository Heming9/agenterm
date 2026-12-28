//! The interpreter is selected once when a terminal is created.
#[cfg(windows)]
mod cmd;
#[cfg(unix)]
mod posix;
#[cfg(windows)]
mod powershell;

use super::{ApiError, ApiResult, Result, Setup, code, process, random};
use std::{
    io::Write,
    path::{Path, PathBuf},
    process::Command,
};

#[derive(Clone, Copy, serde::Deserialize)]
#[serde(rename_all = "lowercase")]
pub(super) enum Selection {
    Cmd,
    PowerShell,
}

pub(super) enum Shell {
    #[cfg(unix)]
    Posix(String),
    #[cfg(windows)]
    PowerShell(PathBuf),
    #[cfg(windows)]
    Cmd,
}

#[cfg(windows)]
pub(crate) fn supported_shells() -> &'static str {
    if powershell::executable().is_some() {
        "cmd,powershell"
    } else {
        "cmd"
    }
}

impl Shell {
    pub(super) fn platform_default() -> Self {
        #[cfg(unix)]
        {
            Self::Posix(posix::default_path())
        }
        #[cfg(windows)]
        {
            Self::Cmd
        }
    }

    pub(super) fn select(choice: Option<Selection>) -> ApiResult<Self> {
        match choice {
            None => Ok(Self::platform_default()),
            #[cfg(windows)]
            Some(Selection::Cmd) => Ok(Self::Cmd),
            #[cfg(windows)]
            Some(Selection::PowerShell) => powershell::executable()
                .map(Self::PowerShell)
                .ok_or_else(|| {
                    ApiError::new(
                        code::CAPABILITY_UNSUPPORTED,
                        "PowerShell is unavailable on this device",
                    )
                }),
            #[cfg(unix)]
            Some(_) => Err(ApiError::new(
                code::CAPABILITY_UNSUPPORTED,
                "Windows shells are unavailable on this device",
            )),
        }
    }

    pub(super) fn name(&self) -> &str {
        match self {
            #[cfg(unix)]
            Self::Posix(path) => Path::new(path).file_name().unwrap().to_str().unwrap(),
            #[cfg(windows)]
            Self::PowerShell(_) => "powershell",
            #[cfg(windows)]
            Self::Cmd => "cmd",
        }
    }

    pub(super) fn marker(&self) -> Result<Vec<u8>> {
        // cmd.exe adds a CRLF before every prompt, even with echo off.
        let prefix = match self {
            #[cfg(windows)]
            Self::Cmd => "\r\n",
            _ => "",
        };
        Ok(format!("{prefix}\x1eagenterm:{}:", random(24)?).into_bytes())
    }

    pub(super) fn spawn(
        &self,
        setup: Option<&Setup>,
        marker: &[u8],
        _directory: &Path,
        _temporary: bool,
    ) -> Result<process::Spawned> {
        let mut command = match self {
            #[cfg(unix)]
            Self::Posix(path) => Command::new(path),
            #[cfg(windows)]
            Self::PowerShell(path) => Command::new(path),
            #[cfg(windows)]
            Self::Cmd => Command::new(super::system_executable("cmd.exe")?),
        };
        if let Some(setup) = setup {
            if !setup.cwd.is_empty() {
                command.current_dir(&setup.cwd);
            }
            command.envs(&setup.env);
        }
        #[cfg(unix)]
        {
            let init = posix::configure(&mut command, self.name(), marker, _temporary);
            process::spawn(command, init.as_bytes())
        }
        #[cfg(windows)]
        {
            match self {
                Self::PowerShell(_) => powershell::configure(&mut command, marker),
                Self::Cmd => cmd::configure(&mut command, marker, _directory)?,
            }
            process::spawn(command)
        }
    }

    pub(super) fn submit(&self, directory: &Path, command: &str) -> Result<Vec<u8>> {
        match self {
            #[cfg(unix)]
            Self::Posix(_) => posix::submit(directory, command),
            #[cfg(windows)]
            Self::PowerShell(_) => powershell::submit(directory, command),
            #[cfg(windows)]
            Self::Cmd => cmd::submit(directory, command),
        }
    }
}

fn write_script(directory: &Path, extension: &str, source: &[u8]) -> Result<PathBuf> {
    let path = directory.join(format!("{}.{extension}", random(8)?));
    let mut file = crate::storage::open_private(&path)?;
    file.write_all(source).map_err(|e| e.to_string())?;
    Ok(path)
}

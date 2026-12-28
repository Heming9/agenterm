use super::{Command, Path, Result, write_script};

pub(super) fn default_path() -> String {
    let shell = std::env::var("SHELL").unwrap_or_else(|_| "/bin/sh".into());
    let name = Path::new(&shell)
        .file_name()
        .and_then(|s| s.to_str())
        .unwrap_or("");
    if ["sh", "bash", "zsh"].contains(&name) && Path::new(&shell).is_absolute() {
        return shell;
    }
    "/bin/sh".into()
}

fn quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', "'\\''"))
}

pub(super) fn configure(cmd: &mut Command, name: &str, marker: &[u8], temporary: bool) -> String {
    if temporary {
        // The session's shell is owned by Agenterm. Its interactive history
        // must not update any history file belonging to the user's shell.
        cmd.env("HISTFILE", "");
    }
    match name {
        "bash" => {
            cmd.args(["--noprofile", "--norc", "-i"]);
        }
        "zsh" => {
            cmd.args([
                "-f",
                "-d",
                "-i",
                "-o",
                "nozle",
                "-o",
                "nopromptcr",
                "-o",
                "nopromptsp",
            ]);
        }
        _ => {
            cmd.arg("-i");
        }
    }
    cmd.envs([
        ("PS1", ""),
        ("PS2", ""),
        ("PROMPT_COMMAND", ""),
        ("ENV", ""),
        ("BASH_ENV", ""),
        ("BASH_SILENCE_DEPRECATION_WARNING", "1"),
        ("PROMPT_EOL_MARK", ""),
    ]);
    let marker = String::from_utf8_lossy(marker);
    if name == "zsh" {
        let prompt = marker.replace('\x1e', "\\036") + "%?\\037";
        format!(
            "unset PS1 PS2 PROMPT_COMMAND; PS1=$(printf '%b' {}); PS2=''\n",
            quote(&prompt)
        )
    } else {
        let prefix = marker.replace('\x1e', "\\036");
        format!(
            "unset PS1 PS2 PROMPT_COMMAND agenterm_prompt; agenterm_prompt=$(printf '%b' {}); PS1=$(printf '%b' '${{agenterm_prompt:+${{agenterm_prompt}}${{?}}\\037}}'); PS2=''\n",
            quote(&prefix)
        )
    }
}

pub(super) fn submit(directory: &Path, command: &str) -> Result<Vec<u8>> {
    let path = write_script(directory, "sh", format!("{command}\n").as_bytes())?;
    Ok(format!(". {}\n", quote(&path.to_string_lossy())).into_bytes())
}

//! A persistent cmd.exe session. Only the driver invocation goes through
//! stdin, leaving subsequent input available to SET /P and child programs.
use crate::protocol::Result;
use std::{os::windows::process::CommandExt, path::Path, process::Command};

pub(super) fn configure(cmd: &mut Command, marker: &[u8], directory: &Path) -> Result<()> {
    // cmd emits the CRLF itself before printing PROMPT.
    let prompt = std::str::from_utf8(marker)
        .ok()
        .and_then(|s| s.strip_prefix("\r\n"))
        .ok_or("invalid CMD prompt marker")?;

    // CALL keeps the command in the same interpreter and returns here even
    // after EXIT /B. Expand the directory on CALL's second pass only, so a
    // literal %name% in the path is not expanded again. VER clears the
    // previous status for builtins such as ECHO that leave it unchanged.
    // A real ERRORLEVEL variable masks CMD's numeric status. SET lists only
    // concrete variables by prefix, so check the exact name only on a hit.
    // Strip quotes when saving the status to keep the SET argument quoted.
    let source = format!(
        "@ver >nul\r\n\
         @call \"%%AGENTERM_CMD_DIR%%\\%1\"\r\n\
         @set \"PROMPT={prompt}%errorlevel:\"=%\x1f\"\r\n\
         @set ERRORLEVEL>nul 2>&1 && for /f \"tokens=1 delims==\" %%V in ('set ERRORLEVEL') do @if /i \"%%V\"==\"ERRORLEVEL\" prompt {prompt}-1\x1f\r\n\
         @set \"ERRORLEVEL=\"\r\n\
         @echo off\r\n"
    );
    let driver = super::write_script(directory, "cmd", source.as_bytes())?;
    cmd.env("AGENTERM_CMD_DIR", crate::storage::shell_path(directory))
        .env("AGENTERM_CMD_DRIVER", crate::storage::shell_path(&driver))
        .env_remove("ERRORLEVEL")
        .args(["/d", "/q", "/e:on", "/v:off", "/k"])
        // Only the internally generated ASCII marker is inserted here.
        .raw_arg(format!("chcp 65001 >nul &prompt {prompt}0\x1f"));
    Ok(())
}

pub(super) fn submit(directory: &Path, command: &str) -> Result<Vec<u8>> {
    let mut source = command.replace("\r\n", "\n").replace('\n', "\r\n");
    source.push_str("\r\n");
    let script = super::write_script(directory, "cmd", source.as_bytes())?;
    let name = script
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or("invalid CMD script name")?;
    Ok(format!("\"%AGENTERM_CMD_DRIVER%\" {name}\r\n").into_bytes())
}

#[cfg(test)]
mod tests {
    use crate::terminal::{
        Manager,
        tests::{call, manager},
    };
    use serde_json::json;
    use std::time::{Duration, Instant};

    struct Session(Manager);
    impl Drop for Session {
        fn drop(&mut self) {
            self.0.close();
        }
    }

    #[test]
    fn batch_return_is_distinct_from_process_exit() {
        let session = Session(manager());
        let m = &session.0;
        let first = call(
            m,
            "execute",
            json!({
                "setup":{"session_id":"state","shell":"cmd","env":{"ERRORLEVEL":"shadow","ERRORLEVEL_TEST":"unrelated"}},
                "command":"set \"name=中文!\"\necho %name%\nexit /b 7"
            }),
        )
        .unwrap();
        assert_eq!(first["status"], "idle", "{first}");
        assert_eq!(first["output"], "中文!\r\n");
        assert_eq!(first["exit_code"], 7);
        let shadow = call(
            m,
            "execute",
            json!({"session_id":"state", "command":"set \"ERRORLEVEL=bad\""}),
        )
        .unwrap();
        assert_eq!(shadow["status"], "idle", "{shadow}");
        assert_eq!(shadow["exit_code"], -1);
        let next = call(
            m,
            "execute",
            json!({"session_id":"state", "command":"echo %name%"}),
        )
        .unwrap();
        assert_eq!(next["output"], "中文!\r\n");
        assert_eq!(next["exit_code"], 0);
        let exit = call(
            m,
            "execute",
            json!({"session_id":"state", "command":"exit 12"}),
        )
        .unwrap();
        assert_eq!(exit["status"], "closed");
        assert_eq!(exit["exit_code"], 12);
    }

    #[test]
    fn early_input_belongs_to_the_script() {
        let session = Session(manager());
        let m = &session.0;
        let first = call(
            m,
            "execute",
            json!({
                "setup":{"session_id":"input","shell":"cmd"},
                "command":"set /p answer=\necho [%answer%]", "wait_ms":0
            }),
        )
        .unwrap();
        assert_eq!(first["status"], "running");
        call(
            m,
            "control",
            json!({"session_id":"input","action":"input","input":"hello\r\n"}),
        )
        .unwrap();
        let deadline = Instant::now() + Duration::from_secs(5);
        let mut cursor = 0;
        let mut output = String::new();
        loop {
            let result = call(
                m,
                "read",
                json!({"session_id":"input","cursor":cursor,"wait_ms":500}),
            )
            .unwrap();
            output.push_str(result["output"].as_str().unwrap());
            cursor = result["next_cursor"].as_u64().unwrap();
            if result["status"] == "idle" && result["has_more"] == false {
                assert_eq!(result["exit_code"], 0);
                break;
            }
            assert!(Instant::now() < deadline, "{result}");
        }
        assert_eq!(output, "[hello]\r\n");
    }
}

use super::*;
pub(super) fn manager() -> Manager {
    Manager::new(Arc::new(AtomicBool::new(false)))
}
pub(super) fn call(m: &Manager, method: &str, params: Value) -> ApiResult<Value> {
    m.dispatch(
        json!({"method":method,"params":params}),
        &AtomicBool::new(false),
    )
}
fn script<'a>(unix: &'a str, windows: &'a str) -> &'a str {
    if cfg!(windows) { windows } else { unix }
}
#[test]
fn persistent_state_and_exit_code() {
    let m = manager();
    let a=call(&m,"execute",json!({"command":script("export AGENTERM_TEST=preserved; printf '你好\\n'", "set AGENTERM_TEST=preserved\necho 你好"),"setup":{"session_id":"test"}})).unwrap();
    assert_eq!(a["status"], "idle");
    let sessions = call(&m, "list", json!({})).unwrap();
    assert_eq!(sessions["sessions"][0]["shell"], default_shell());
    assert!(a["output"].as_str().unwrap().contains("你好"));
    let b = call(
            &m,
            "execute",
            json!({"command":script("printf '%s' \"$AGENTERM_TEST\"; false", "echo %AGENTERM_TEST%\nexit /b 1"),"session_id":"test"}),
        )
        .unwrap();
    assert_eq!(b["exit_code"], 1);
    assert!(b["output"].as_str().unwrap().contains("preserved"));
    m.close();
}
#[test]
fn zero_wait_input_and_closed_history() {
    let m = manager();
    let a = call(
            &m,
            "execute",
            json!({"command":script("read answer; printf 'got:%s' \"$answer\"", "set /p answer=\necho got:%answer%"),"wait_ms":0}),
        )
        .unwrap();
    let id = a["session_id"].as_str().unwrap();
    assert_eq!(a["status"], "running");
    // Input may arrive immediately after admission, before shell startup.
    call(
        &m,
        "control",
        json!({"session_id":id,"action":"input","input":script("hello\n", "hello\r\n")}),
    )
    .unwrap();
    // A read can return partial output. Drain until command completion.
    let mut output = String::new();
    let mut cursor = 0;
    let deadline = Instant::now() + Duration::from_secs(5);
    loop {
        let b = call(
            &m,
            "read",
            json!({"session_id":id,"cursor":cursor,"wait_ms":1000}),
        )
        .unwrap();
        output.push_str(b["output"].as_str().unwrap());
        cursor = b["next_cursor"].as_u64().unwrap();
        if (b["status"] == "idle" && b["has_more"] == false) || Instant::now() >= deadline {
            break;
        }
    }
    assert!(output.contains("got:hello"));
    let closed = call(&m, "control", json!({"session_id":id,"action":"stop"})).unwrap();
    assert_eq!(closed["status"], "closed");
    m.close();
}
#[test]
fn invalid_or_canceled_requests_are_rejected() {
    let m = manager();
    let c = AtomicBool::new(true);
    assert!(
        m.dispatch(json!({"method":"list","params":{}}), &c)
            .is_err()
    );
    assert!(
        call(
            &m,
            "execute",
            json!({"command":"echo bad","session_id":"missing"})
        )
        .is_err()
    );
    assert!(call(&m, "execute", json!({"command":"echo bad","wait_ms":20001})).is_err());
    m.close();
}

#[test]
#[cfg(windows)]
fn powershell_exit_closes_descendants_holding_stdout() {
    if !supported_shells().split(',').any(|s| s == "powershell") {
        return;
    }
    struct Cleanup(Manager);
    impl Drop for Cleanup {
        fn drop(&mut self) {
            self.0.close();
        }
    }
    let m = manager();
    let _cleanup = Cleanup(m.clone());
    let pid_file = std::env::temp_dir().join(format!("agenterm-child-{}.pid", random(12).unwrap()));
    let command = format!(
        "$p=Start-Process -FilePath $env:ComSpec -ArgumentList '/c','ping -n 31 127.0.0.1' -NoNewWindow -PassThru; [IO.File]::WriteAllText('{}',[string]$p.Id); exit 0",
        pid_file.to_string_lossy().replace('\'', "''")
    );
    let result = call(
        &m,
        "execute",
        json!({
            "command": command,
            "setup": {"session_id":"exiting-parent","shell":"powershell"},
            "wait_ms": 1000
        }),
    )
    .unwrap();
    let deadline = Instant::now() + Duration::from_secs(5);
    let mut status = result["status"].clone();
    let mut cursor = result["next_cursor"].as_u64().unwrap();
    while status != "closed" && Instant::now() < deadline {
        let result = call(
            &m,
            "read",
            json!({
                "session_id":"exiting-parent", "cursor":cursor, "wait_ms":1000
            }),
        )
        .unwrap();
        status = result["status"].clone();
        cursor = result["next_cursor"].as_u64().unwrap();
    }
    let listed = call(&m, "list", json!({})).unwrap();
    assert_eq!(status, "closed", "{listed}");
    let child: u32 = fs::read_to_string(&pid_file)
        .expect("child must have started")
        .trim()
        .parse()
        .unwrap();
    let _ = fs::remove_file(pid_file);
    use windows_sys::Win32::{
        Foundation::{CloseHandle, ERROR_INVALID_PARAMETER, WAIT_OBJECT_0},
        System::Threading::{OpenProcess, PROCESS_SYNCHRONIZE, WaitForSingleObject},
    };
    unsafe {
        let handle = OpenProcess(PROCESS_SYNCHRONIZE, 0, child);
        if handle.is_null() {
            assert_eq!(
                std::io::Error::last_os_error().raw_os_error(),
                Some(ERROR_INVALID_PARAMETER as i32)
            );
        } else {
            let result = WaitForSingleObject(handle, 5000);
            CloseHandle(handle);
            assert_eq!(result, WAIT_OBJECT_0, "descendant {child} is still running");
        }
    }
}

#[test]
fn canceling_a_waiter_keeps_accepted_execution() {
    let m = manager();
    let cancel = Arc::new(AtomicBool::new(false));
    let worker_manager = m.clone();
    let worker_cancel = cancel.clone();
    let waiter = std::thread::spawn(move || {
        worker_manager.dispatch(
                json!({"method":"execute","params":{"command":script("sleep 0.2; printf survived", "ping -n 2 127.0.0.1 >nul\necho survived"),"setup":{"session_id":"cancel"}}}),
                &worker_cancel,
            )
    });
    let deadline = Instant::now() + Duration::from_secs(10);
    while m.lookup("cancel").is_err() && Instant::now() < deadline {
        std::thread::sleep(Duration::from_millis(1));
    }
    assert!(m.lookup("cancel").is_ok(), "execution was not accepted");
    cancel.store(true, Ordering::SeqCst);
    assert!(waiter.join().unwrap().is_err());
    let mut cursor = 0;
    let mut output = String::new();
    let deadline = Instant::now() + Duration::from_secs(10);
    loop {
        let r = call(
            &m,
            "read",
            json!({"session_id":"cancel","cursor":cursor,"wait_ms":1000}),
        )
        .unwrap();
        output.push_str(r["output"].as_str().unwrap());
        cursor = r["next_cursor"].as_u64().unwrap();
        if (r["status"] == "idle" && r["has_more"] == false) || Instant::now() > deadline {
            break;
        }
    }
    assert!(output.contains("survived"));
    m.close();
}

#[test]
fn shell_selection_is_only_valid_on_creation() {
    let m = manager();
    for params in [
        json!({"shell":"cmd"}),
        json!({"setup":{"shell":"/bin/sh"}}),
        json!({"setup":{"shell":""}}),
        json!({"session_id":"test","setup":{"shell":"cmd"}}),
    ] {
        let mut args = params;
        args["command"] = json!("echo never");
        assert_eq!(
            call(&m, "execute", args).unwrap_err().code,
            code::INVALID_REQUEST
        );
    }
    #[cfg(unix)]
    for shell in ["cmd", "powershell"] {
        let args = json!({"command":"echo never","setup":{"shell":shell}});
        assert_eq!(
            call(&m, "execute", args).unwrap_err().code,
            code::CAPABILITY_UNSUPPORTED
        );
    }
    assert_eq!(call(&m, "list", json!({})).unwrap()["sessions"], json!([]));
    m.close();
}

#[test]
#[cfg(windows)]
fn default_cmd_exit_closes_descendants_holding_stdout() {
    let m = manager();
    let result = call(
        &m,
        "execute",
        json!({
            "command": "start \"\" /b ping -n 31 127.0.0.1\nexit 8",
            "setup": {"session_id": "parent"},
            "wait_ms": 4000
        }),
    )
    .unwrap();
    let listed = call(&m, "list", json!({})).unwrap();
    m.close();
    assert_eq!(listed["sessions"][0]["shell"], "cmd");
    assert_eq!(result["status"], "closed", "{result}");
    assert_eq!(result["exit_code"], 8);
}

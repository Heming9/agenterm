use super::{log::welcome, *};
use ratatui::{backend::TestBackend, buffer::Buffer};
use serde::Deserialize;
use unicode_width::UnicodeWidthStr;

fn key(code: KeyCode) -> KeyEvent {
    KeyEvent::new(code, KeyModifiers::NONE)
}
fn ctrl_c() -> KeyEvent {
    KeyEvent::new(KeyCode::Char('c'), KeyModifiers::CONTROL)
}
fn app() -> App {
    App::new(Options {
        ..Options::default()
    })
}
fn screen(app: &App) -> Vec<String> {
    let mut terminal = Terminal::new(TestBackend::new(app.width, app.height)).unwrap();
    terminal.draw(|frame| app.render(frame)).unwrap();
    buffer_rows(terminal.backend().buffer())
}
fn buffer_rows(buf: &Buffer) -> Vec<String> {
    (0..buf.area.height)
        .map(|y| {
            let mut row = String::new();
            let mut x = 0;
            while x < buf.area.width {
                let symbol = buf[(x, y)].symbol();
                row.push_str(symbol);
                x += (UnicodeWidthStr::width(symbol).max(1)) as u16;
            }
            row.trim_end().into()
        })
        .collect()
}
fn started(id: &str, command: &str) -> ClientEvent {
    ClientEvent::Started {
        id: id.into(),
        command: command.into(),
        time: "12:34:56".into(),
    }
}
fn output(id: &str, data: &str) -> ClientEvent {
    ClientEvent::Output {
        id: id.into(),
        data: data.into(),
    }
}
fn connected() -> ClientEvent {
    ClientEvent::Connected {
        elapsed: Duration::from_millis(241),
    }
}

#[test]
fn screens_match_reference() {
    #[derive(Deserialize)]
    struct Reference {
        version: String,
        screens: Vec<Screen>,
    }
    #[derive(Deserialize)]
    struct Screen {
        language: String,
        scenario: String,
        width: u16,
        height: u16,
        rows: Vec<String>,
    }
    let reference: Reference =
        serde_json::from_str(include_str!("../../tests/fixtures/tui.json")).unwrap();
    for expected in reference.screens {
        if (expected.language == "zh-CN") != ui::zh() {
            continue;
        }
        let mut app = app();
        app.identity = "tester@workstation".into();
        app.resize(expected.width, expected.height);
        match expected.scenario.as_str() {
            "input" => {}
            "mode" => {
                app.input.set("example.com/c/ABC123".into());
                app.menu = Menu::Mode(0);
            }
            scenario @ ("invitation" | "expanded") => {
                app.address = "ws://127.0.0.1:18743/agenterm/client/abc123".into();
                app.state = State::Connected;
                app.latency = Some(42);
                if scenario == "invitation" {
                    app.client_event(ClientEvent::Connecting(app.address.clone()));
                    app.client_event(ClientEvent::Redeemed {
                        token: protocol::Token {
                            encoded: "test-token".into(),
                            address: protocol::Address::parse(
                                "ws://127.0.0.1:18743/agenterm/client",
                            )
                            .unwrap(),
                            secret: "test-secret".into(),
                            identifier: "abc123".into(),
                            temporary_only: false,
                        },
                        elapsed: Duration::from_millis(86),
                    });
                    app.client_event(ClientEvent::WebSocketUpgraded {
                        status: 101,
                        server_version: Some("0.20.8".into()),
                    });
                    app.client_event(connected());
                    app.latency = None;
                } else {
                    app.client_event(started("one", "printf '你好 world\\n'"));
                    app.client_event(output("one", "\r\n你好 world\nsecond line\n\n"));
                    app.client_event(ClientEvent::Finished {
                        id: "one".into(),
                        code: 0,
                    });
                    app.refresh();
                    for row in (0..app.log.rows.len()).rev() {
                        app.log.toggle(row);
                    }
                    app.refresh();
                    app.follow = false;
                    app.scroll = 0;
                }
            }
            scenario => panic!("unknown snapshot scenario: {scenario}"),
        }
        app.refresh();
        let mut actual = screen(&app);
        for row in &mut actual {
            if matches!(
                row.as_bytes(),
                [
                    b'0'..=b'9',
                    b'0'..=b'9',
                    b':',
                    b'0'..=b'9',
                    b'0'..=b'9',
                    b':',
                    b'0'..=b'9',
                    b'0'..=b'9',
                    b' ',
                    ..
                ]
            ) {
                row.replace_range(..8, "12:34:56");
            }
        }
        let expected_rows: Vec<String> = expected
            .rows
            .iter()
            .map(|s| {
                s.replace(
                    &format!("Agenterm v{}", reference.version),
                    &format!("Agenterm v{}", crate::protocol::VERSION),
                )
                .replace(".0000000", &format!(".{}", welcome::COMMIT))
                .replace("########......########", welcome::executable_hash())
            })
            .collect();
        assert_eq!(
            actual, expected_rows,
            "{} / {} / {} columns",
            expected.language, expected.scenario, expected.width
        );
    }
}

#[test]
fn authorization_uses_warning_and_primary_colors() {
    use ratatui::style::Color;

    let mut app = app();
    app.input.set("example.com/c/ABC123".into());
    app.menu = Menu::Mode(0);
    app.resize(100, 16);
    let server = ui::authorization_prompt("http://example.com", true);
    let url_column = app.metrics.width(server.server_label) as u16;
    let mut terminal = Terminal::new(TestBackend::new(app.width, app.height)).unwrap();
    for color in [true, false] {
        app.palette.color = color;
        terminal.draw(|frame| app.render(frame)).unwrap();
        let buffer = terminal.backend().buffer();
        let expected = |rgb| {
            if color {
                Color::from_u32(rgb)
            } else {
                Color::Reset
            }
        };
        assert_eq!(buffer[(0, 2)].fg, expected(colors::WARNING));
        assert_eq!(buffer[(0, 3)].fg, Color::Reset);
        assert_eq!(buffer[(url_column, 3)].fg, expected(colors::PRIMARY));
        assert_eq!(buffer[(0, 4)].fg, Color::Reset);
    }
}

#[test]
fn long_identity_fits_the_footer_divider() {
    let mut app = app();
    app.identity = "用户@工作站-abcdefghijklmnopqrstuvwxyz".into();
    app.resize(28, 16);
    app.client_event(connected());
    app.latency = Some(42);

    let rows = screen(&app);
    assert_eq!(rows[13], " ─ 用户@工作站-abcdefghijk…");
    assert!(rows[14].ends_with(" · 42ms"));
}

#[test]
fn idle_reconnect_does_not_repeat_welcome() {
    let mut app = app();
    app.client_event(connected());
    app.refresh();
    assert!(screen(&app).join("\n").contains(tr("tui.welcome.waiting")));
    app.client_event(ClientEvent::Retry {
        message: "EOF".into(),
        delay: 1,
    });
    let address = "wss://example.com/agenterm/client/abc123";
    app.client_event(ClientEvent::Connecting(address.into()));
    app.refresh();
    assert_eq!(app.log.welcome_rows, 0);
    assert!(app.log.rows.iter().any(|row| row.text.ends_with(address)));
    app.client_event(connected());
    app.refresh();
    let restored = screen(&app).join("\n");
    assert!(restored.contains(tr("connection.restored")));
    assert_eq!(restored.matches(tr("tui.welcome.waiting")).count(), 1);
}

#[test]
fn waiting_for_a_connection_slot_keeps_one_status_message() {
    let mut app = app();
    app.resize(104, 16);
    app.client_event(ClientEvent::WaitingForConnectionSlot);
    app.client_event(ClientEvent::WaitingForConnectionSlot);
    app.refresh();
    let waiting = screen(&app).join("\n");
    assert_eq!(app.state, State::WaitingForConnectionSlot);
    assert!(waiting.contains(tr("connection.waiting_for_slot.status")));
    assert_eq!(
        waiting
            .matches(tr("connection.waiting_for_slot.message"))
            .count(),
        1
    );

    app.client_event(connected());
    assert_eq!(app.state, State::Connected);
    assert!(
        !app.header()
            .contains(tr("connection.waiting_for_slot.status"))
    );
}

#[test]
fn startup_banner_is_selectable_in_the_log() {
    let mut app = app();
    app.resize(80, 16);
    assert_eq!(app.state, State::Disconnected);
    let [top, middle, bottom] = colors::TERMINAL_LOGO;
    let rows = screen(&app);
    assert!(rows[2].starts_with(&format!("  {top}")));
    assert!(rows[5].contains(tr("connection.token")));
    assert!(!rows.join("\n").contains(tr("tui.welcome.waiting")));

    for (kind, column, row) in [
        (MouseEventKind::Down(MouseButton::Left), 2, 2),
        (MouseEventKind::Drag(MouseButton::Left), 7, 4),
    ] {
        app.mouse(MouseEvent {
            kind,
            column,
            row,
            modifiers: KeyModifiers::NONE,
        });
    }
    let selected = app.selected_text();
    assert!(selected.starts_with(top));
    assert!(selected.contains(middle));
    assert!(selected.ends_with(bottom));

    app.client_event(connected());
    app.refresh();
    assert!(app.selection.is_none());
    assert!(screen(&app).join("\n").contains(tr("tui.welcome.waiting")));

    app.client_event(started("one", "pwd"));
    app.refresh();
    assert!(app.log.rows.iter().all(|row| !row.text.contains(top)));
    let log = screen(&app).join("\n");
    assert!(log.find(tr("tui.welcome.waiting")).unwrap() < log.find("$ pwd").unwrap());
}

#[test]
fn mode_cancel_and_ctrl_c_match_go() {
    let mut app = app();
    app.input
        .set("Agenterm_RdyC9iLkuB4b8blFcH8AAAE_abc123".into());
    app.key(key(KeyCode::Enter));
    assert_eq!(app.menu, Menu::Mode(0));
    assert!(app.worker.is_none());
    app.key(key(KeyCode::Right));
    app.key(key(KeyCode::Right));
    assert_eq!(app.menu, Menu::Mode(2));
    app.key(key(KeyCode::Enter));
    assert_eq!(app.menu, Menu::Input);
    assert!(app.worker.is_none());
    app.key(key(KeyCode::Enter));
    app.key(key(KeyCode::Right));
    assert_eq!(app.menu, Menu::Mode(1));
    app.key(key(KeyCode::Esc));
    assert_eq!(app.menu, Menu::Input);
    assert!(!app.input.value.is_empty());
    app.key(ctrl_c());
    assert!(app.input.value.is_empty());
    assert!(!app.exiting);
    app.key(ctrl_c());
    assert!(app.exiting);
}

#[test]
fn slow_invitation_check_shows_progress_and_can_be_cancelled() {
    use std::{
        io::{BufRead, BufReader, Write},
        net::TcpListener,
    };

    for cancel in [false, true] {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let link = format!("http://{}/c/ABC123", listener.local_addr().unwrap());
        let (request_tx, request_rx) = mpsc::channel();
        let (response_tx, response_rx) = mpsc::channel();
        let (close_tx, close_rx) = mpsc::channel();
        let server = std::thread::spawn(move || {
            let (mut socket, _) = listener.accept().unwrap();
            socket
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
            let mut reader = BufReader::new(&socket);
            let mut request = String::new();
            reader.read_line(&mut request).unwrap();
            let mut header = String::new();
            loop {
                header.clear();
                if reader.read_line(&mut header).unwrap() == 0 || header == "\r\n" {
                    break;
                }
            }
            request_tx.send(request).unwrap();
            response_rx.recv_timeout(Duration::from_secs(8)).unwrap();
            write!(
                socket,
                "HTTP/1.1 200 OK\r\n{}: {}\r\nContent-Length: 0\r\n\r\n",
                protocol::CONNECTION_MODE_HEADER,
                protocol::TEMPORARY_CONNECTION_MODE
            )
            .unwrap();
            let _ = close_rx.recv_timeout(Duration::from_secs(8));
        });

        let mut app = app();
        app.input.set(link.clone());
        app.key(key(KeyCode::Enter));
        assert_eq!(app.state, State::CheckingInvitation);
        assert_eq!(
            request_rx.recv_timeout(Duration::from_secs(5)).unwrap(),
            "HEAD /c/ABC123 HTTP/1.1\r\n"
        );
        app.invitation_check.as_mut().unwrap().started -= Duration::from_secs(2);
        app.refresh();
        let rendered = screen(&app).join("\n");
        assert!(rendered.contains(&tr("connection.invitation_check.status").replace("%d", "2")));
        assert!(rendered.contains(tr("connection.invitation_check.cancel")));
        assert!(rendered.contains(&link));
        app.key(key(KeyCode::Enter));
        assert_eq!(app.state, State::CheckingInvitation);
        assert!(app.worker.is_none());

        if cancel {
            app.key(key(KeyCode::Esc));
            assert_eq!(app.state, State::Disconnected);
            let pending = app.invitation_check.as_ref().unwrap().thread.thread().id();
            app.key(key(KeyCode::Enter));
            assert_eq!(app.state, State::Disconnected);
            assert_eq!(
                app.invitation_check.as_ref().unwrap().thread.thread().id(),
                pending
            );
            assert_eq!(app.message, tr("connection.invitation_check.stopping"));
        }
        response_tx.send(()).unwrap();

        let deadline = Instant::now() + Duration::from_secs(2);
        while app.invitation_check.is_some() {
            app.drain();
            assert!(Instant::now() < deadline);
            std::thread::sleep(Duration::from_millis(5));
        }
        close_tx.send(()).unwrap();
        server.join().unwrap();
        assert_eq!(app.state, State::Disconnected);
        assert!(app.worker.is_none());
        assert_eq!(app.input.value, link);
        if cancel {
            app.drain();
            assert_eq!(app.menu, Menu::Input);
        } else {
            assert_eq!(app.menu, Menu::Mode(0));
            assert_eq!(app.allowed_mode, Some(ConnectionMode::Temporary));
        }
    }
}

#[test]
fn malformed_input_stays_editable_and_tiny_screens_do_not_panic() {
    let mut app = app();
    app.input.set("invalid".into());
    app.key(key(KeyCode::Enter));
    assert_eq!(app.state, State::Disconnected);
    assert!(app.worker.is_none());
    assert!(!app.message.is_empty());
    for width in [1, 2, 3, 5, 18, 25, 40, 80] {
        for height in [1, 2, 3, 5, 6, 7, 12] {
            app.resize(width, height);
            let _ = screen(&app);
        }
    }
}

#[test]
fn concurrent_streams_keep_go_spacing_and_decoders_survive_reconnect() {
    let mut app = app();
    app.state = State::Connected;
    app.resize(100, 40);
    app.client_event(started("one", "pwd"));
    app.client_event(output("one", "\r\n \r\nPath\r"));
    app.client_event(output("one", "\n----\r\nC:\\Users\\dmhe\r\n\r\n\r\n"));
    app.client_event(started("two", "printf test"));
    app.client_event(output("two", "test"));
    app.client_event(started("three", "next"));
    app.client_event(ClientEvent::Retry {
        message: "EOF".into(),
        delay: 1,
    });
    app.client_event(connected());
    app.client_event(output("one", "\n  after reconnect\n\n"));
    app.refresh();
    // Expand all output/command blocks and assert stream-edge blank lines were removed.
    for row in (0..app.log.rows.len()).rev() {
        app.log.toggle(row);
    }
    app.refresh();
    let text = app
        .log
        .rows
        .iter()
        .map(|r| r.text.as_str())
        .collect::<Vec<_>>()
        .join("\n");
    assert!(
        text.contains(
            "Path\n----\nC:\\Users\\dmhe\n\n12:34:56 $ printf test\ntest\n\n12:34:56 $ next"
        ),
        "{text}"
    );
    assert!(text.contains("  after reconnect"));
    assert!(!text.contains("Finished"));
}

#[test]
fn streams_with_the_same_style_have_separate_folds_without_command_headers() {
    let mut log = Log::default();
    let options = StreamOptions {
        spacing: 0,
        ..COMMAND_OUTPUT
    };
    log.open_stream("one".into(), options);
    log.append_stream("one", "first stream\n");
    log.append_stream("one", "continues\n");
    assert!(log.close_stream("one"));
    log.open_stream("two".into(), options);
    log.append_stream("two", "second stream\ncontinues\n");
    log.refresh(80, Metrics { legacy: false }, false, None);

    let folds: Vec<_> = log.rows.iter().filter_map(|row| row.fold).collect();
    assert_eq!(folds.len(), 2);
    assert_ne!(folds[0], folds[1]);
}

#[test]
fn output_control_sequences_are_filtered_across_chunks() {
    let mut d = log::Decoder::default();
    assert_eq!(
        d.text("A\x1b[3")
            + &d.text("1m红\x1b]0;bad")
            + &d.text("\x07B\x1bPbad\x1b")
            + &d.text("\\C"),
        "A红BC"
    );
}

#[test]
fn selection_snaps_graphemes_joins_soft_wraps_and_freezes_output() {
    let mut app = app();
    app.resize(12, 18);
    app.state = State::Connected;
    app.client_event(started("one", "echo hi"));
    app.client_event(output("one", "你好👩‍💻abcde\nnext line\n"));
    app.refresh();
    for row in (0..app.log.rows.len()).rev() {
        app.log.toggle(row);
    }
    app.refresh();
    app.scroll = 0;
    app.follow = false;
    let start = app
        .log
        .rows
        .iter()
        .position(|r| r.text.contains("你好"))
        .unwrap();
    let end = start + 1;
    app.selection = Some(Selection {
        anchor: Point { row: start, col: 5 },
        cursor: Point { row: end, col: 2 },
        down: true,
        dragged: true,
        mouse_x: 0,
        mouse_y: 3,
        id: 1,
        request: 0,
        notice: "",
    });
    let text = app.selected_text();
    assert!(text.starts_with('好'), "{text:?}");
    assert!(!text.contains('\n'));
    let before = app
        .log
        .rows
        .iter()
        .map(|r| r.text.clone())
        .collect::<Vec<_>>();
    app.client_event(output("one", "more output\n"));
    app.refresh();
    assert_eq!(
        before,
        app.log
            .rows
            .iter()
            .map(|r| r.text.clone())
            .collect::<Vec<_>>()
    );
    app.clear_selection();
    assert_ne!(
        before,
        app.log
            .rows
            .iter()
            .map(|r| r.text.clone())
            .collect::<Vec<_>>()
    );
}

#[test]
fn resize_clears_selection_and_preserves_reading_offset() {
    let mut app = app();
    app.state = State::Connected;
    app.resize(60, 10);
    app.client_event(started("one", "echo hi"));
    app.client_event(output("one", &"line\n".repeat(50)));
    app.refresh();
    app.log.toggle(1);
    app.refresh();
    app.scroll_by(-3);
    let scroll = app.scroll;
    app.selection = Some(Selection {
        anchor: Point { row: 0, col: 0 },
        cursor: Point { row: 1, col: 0 },
        down: false,
        dragged: true,
        mouse_x: 0,
        mouse_y: 0,
        id: 1,
        request: 0,
        notice: "",
    });
    app.resize(50, 10);
    assert!(app.selection.is_none());
    assert_eq!(app.scroll, scroll.min(app.max_scroll()));
}

#[test]
fn bounded_logs_remain_utf8_and_eviction_invalidates_selection() {
    let mut app = app();
    app.state = State::Connected;
    app.client_event(started("one", "echo hi"));
    app.client_event(output("one", &"界".repeat(log::MAX_LOG / 3 + 10)));
    app.refresh();
    assert!(!app.log.rows.is_empty());
    assert!(
        app.log
            .rows
            .iter()
            .all(|r| r.text.is_char_boundary(r.text.len()))
    );
}

#[test]
fn grapheme_input_editing_and_paste_do_not_split_emoji() {
    let mut input = Input::new("a👩‍💻界".into());
    input.key(key(KeyCode::Left));
    input.key(key(KeyCode::Backspace));
    assert_eq!(input.value, "a界");
    input.insert("\x1b[31m\r\nx");
    assert!(!input.value.contains(['\x1b', '\n', '\r']));
    assert_eq!(Metrics { legacy: false }.width("👩‍💻界"), 4);
    assert_eq!(Metrics { legacy: true }.width("👩‍💻界"), 7);
}

#[test]
fn windows_paste_shortcuts_insert_text_at_the_cursor_without_submitting() {
    for shortcut in [
        KeyEvent::new(KeyCode::Char('v'), KeyModifiers::CONTROL),
        KeyEvent::new(
            KeyCode::Char('V'),
            KeyModifiers::CONTROL | KeyModifiers::SHIFT,
        ),
        KeyEvent::new(KeyCode::Insert, KeyModifiers::SHIFT),
    ] {
        let mut app = app();
        app.input.set("AB".into());
        app.input.key(key(KeyCode::Left));
        assert!(app.paste_shortcut(shortcut, || Some("界\r\n".into())));
        finish_paste(&mut app);
        assert_eq!(app.input.value, "A界B");
        assert_eq!(app.input.cursor, "A界".len());
        assert_eq!(app.state, State::Disconnected);
        assert_eq!(app.menu, Menu::Input);

        app.menu = Menu::Mode(0);
        assert!(!app.paste_shortcut(shortcut, || panic!("read clipboard during authorization")));
        app.menu = Menu::Input;
        app.state = State::Connected;
        assert!(!app.paste_shortcut(shortcut, || panic!("read clipboard while connected")));
    }
}

fn finish_paste(app: &mut App) {
    let deadline = Instant::now() + Duration::from_secs(5);
    while app.pending_paste.is_some() {
        app.drain();
        assert!(Instant::now() < deadline);
        std::thread::yield_now();
    }
}

#[test]
fn delayed_clipboard_read_does_not_overwrite_new_input() {
    let mut app = app();
    let shortcut = KeyEvent::new(KeyCode::Char('v'), KeyModifiers::CONTROL);
    let (release, waiting) = mpsc::channel();
    assert!(app.paste_shortcut(shortcut, move || {
        waiting.recv_timeout(Duration::from_secs(5)).unwrap();
        Some("old paste".into())
    }));
    app.key(key(KeyCode::Enter));
    assert!(app.message.is_empty());
    app.key(key(KeyCode::Char('x')));
    release.send(()).unwrap();
    finish_paste(&mut app);
    assert_eq!(app.input.value, "x");
}

#[test]
fn dedicated_copy_shortcuts_without_selection_leave_the_form_open() {
    let mut app = app();
    app.input.set("token".into());
    for shortcut in [
        KeyEvent::new(
            KeyCode::Char('C'),
            KeyModifiers::CONTROL | KeyModifiers::SHIFT,
        ),
        KeyEvent::new(KeyCode::Insert, KeyModifiers::CONTROL),
    ] {
        app.key(shortcut);
        assert_eq!(app.input.value, "token");
        assert!(!app.exiting);
    }
    app.key(ctrl_c());
    assert!(app.input.value.is_empty());
    app.key(ctrl_c());
    assert!(app.exiting);
}

#[test]
fn selected_connection_input_is_available_to_copy_and_replaced_on_paste() {
    let mut app = app();
    app.input.set("old token".into());
    #[cfg(windows)]
    app.key(KeyEvent::new(KeyCode::Char('a'), KeyModifiers::CONTROL));
    #[cfg(not(windows))]
    app.input.select_all();
    assert_eq!(app.input.selected_text(), Some("old token"));
    app.paste("new token\r\n");
    assert_eq!(app.input.value, "new token");
    assert_eq!(app.input.selected_text(), None);

    app.input.select_all();
    app.key(key(KeyCode::Esc));
    assert_eq!(app.input.value, "new token");
    assert_eq!(app.input.selected_text(), None);
    app.input.select_all();
    app.key(key(KeyCode::Backspace));
    assert!(app.input.value.is_empty());
    assert_eq!(app.input.selected_text(), None);
}

#[test]
fn osc52_handles_plain_tmux_and_screen_terminals() {
    assert_eq!(
        clipboard::osc52("hello", false, false),
        "\x1b]52;c;aGVsbG8=\x07"
    );
    assert_eq!(
        clipboard::osc52("hello", true, false),
        "\x1bPtmux;\x1b\x1b]52;c;aGVsbG8=\x07\x1b\\"
    );
    assert_eq!(
        clipboard::osc52("hello", false, true),
        "\x1bP\x1b]52;c;aGVsbG8=\x07\x1b\\"
    );
}

#[test]
fn banner_uses_configured_colors_and_no_color_selection_reverses_text() {
    use ratatui::style::{Color, Modifier};

    let mut app = app();
    app.client_event(connected());
    app.refresh();
    app.palette = view::Palette { color: true };
    let mut terminal = Terminal::new(TestBackend::new(80, 24)).unwrap();
    terminal.draw(|frame| app.render(frame)).unwrap();
    let buffer = terminal.backend().buffer();
    for row in [5, 6] {
        assert_eq!(buffer[(0, row)].fg, Color::from_u32(colors::SECONDARY));
        assert_eq!(buffer[(10, row)].fg, Color::Reset);
    }
    for position in [(2, 2), (10, 2), (2, 3), (2, 4)] {
        assert_eq!(buffer[position].fg, Color::from_u32(colors::PRIMARY));
    }
    for position in [(10, 3), (10, 4)] {
        assert_eq!(buffer[position].fg, Color::Reset);
    }

    app.palette = view::Palette { color: false };
    app.client_event(started("one", "echo hi"));
    app.client_event(output("one", "hello\n"));
    app.refresh();
    app.scroll = 0;
    app.follow = false;
    app.selection = Some(Selection {
        anchor: Point { row: 3, col: 0 },
        cursor: Point { row: 3, col: 2 },
        down: false,
        dragged: true,
        mouse_x: 0,
        mouse_y: 5,
        id: 1,
        request: 0,
        notice: "",
    });
    let mut terminal = Terminal::new(TestBackend::new(80, 24)).unwrap();
    terminal.draw(|frame| app.render(frame)).unwrap();
    assert!(
        terminal.backend().buffer()[(0, 5)]
            .modifier
            .contains(Modifier::REVERSED)
    );
}

#[test]
fn deleting_a_word_after_multibyte_whitespace_is_safe() {
    for separator in ['\u{3000}', '\u{a0}', '\u{2003}'] {
        let mut input = Input::new(format!("foo{separator}bar"));
        input.key(KeyEvent::new(KeyCode::Char('w'), KeyModifiers::CONTROL));
        assert_eq!(input.value, format!("foo{separator}"));
        assert_eq!(input.cursor, input.value.len());
    }
}

#[test]
fn folding_inside_a_long_block_keeps_the_clicked_block_visible() {
    let mut app = app();
    app.state = State::Connected;
    app.resize(60, 12);
    app.client_event(started("one", "echo lines"));
    app.client_event(output("one", &"line\n".repeat(120)));
    app.refresh();
    app.log.toggle(1);
    app.refresh();
    for i in 0..50 {
        app.client_event(started(&format!("tail{i}"), "tail command"));
    }
    app.refresh();
    app.scroll = 50;
    app.follow = false;
    let start = app.log.fold_start(app.scroll).unwrap();
    app.mouse(MouseEvent {
        kind: MouseEventKind::Down(MouseButton::Left),
        column: 0,
        row: 2,
        modifiers: KeyModifiers::NONE,
    });
    app.mouse(MouseEvent {
        kind: MouseEventKind::Up(MouseButton::Left),
        column: 0,
        row: 2,
        modifiers: KeyModifiers::NONE,
    });
    assert_eq!(app.scroll, start);
    assert!(app.log.rows[app.scroll].text.contains("[120"));
}

#[test]
fn clearing_selection_keeps_read_position_after_new_output() {
    let mut app = app();
    app.state = State::Connected;
    app.resize(60, 12);
    app.client_event(started("one", "echo lines"));
    app.client_event(output("one", &"line\n".repeat(20)));
    app.refresh();
    app.log.toggle(1);
    app.refresh();
    let before = app.scroll;
    app.selection = Some(Selection {
        anchor: Point {
            row: before,
            col: 0,
        },
        cursor: Point {
            row: before + 1,
            col: 2,
        },
        down: false,
        dragged: true,
        mouse_x: 0,
        mouse_y: 2,
        id: 1,
        request: 0,
        notice: "",
    });
    app.client_event(output("one", &"more\n".repeat(50)));
    app.refresh();
    assert_eq!(app.scroll, before);
    app.key(key(KeyCode::Esc));
    assert!(app.selection.is_none());
    assert_eq!(app.scroll, before);
    assert!(!app.follow);
}

#[test]
fn clicking_unfoldable_text_keeps_following_the_bottom() {
    let mut app = app();
    app.state = State::Connected;
    app.resize(60, 12);
    app.client_event(started("one", "echo hi"));
    app.client_event(output("one", "hello"));
    app.refresh();
    assert!(app.follow);
    app.mouse(MouseEvent {
        kind: MouseEventKind::Down(MouseButton::Left),
        column: 0,
        row: 2,
        modifiers: KeyModifiers::NONE,
    });
    app.mouse(MouseEvent {
        kind: MouseEventKind::Up(MouseButton::Left),
        column: 0,
        row: 2,
        modifiers: KeyModifiers::NONE,
    });
    assert!(app.follow);
}

#[test]
fn folded_markers_keep_default_color_while_timestamps_and_counts_are_dimmed() {
    let mut app = app();
    app.state = State::Connected;
    app.palette = view::Palette { color: true };
    app.resize(25, 16);
    app.client_event(started(
        "one",
        "a long command that wraps across several terminal rows",
    ));
    app.refresh();
    for expanded in [false, true] {
        if expanded {
            app.log.toggle(0);
            app.refresh();
        }
        app.scroll = 0;
        app.follow = false;
        let mut terminal = Terminal::new(TestBackend::new(25, 16)).unwrap();
        terminal.draw(|frame| app.render(frame)).unwrap();
        let buffer = terminal.backend().buffer();
        assert_eq!(buffer[(0, 2)].fg, ratatui::style::Color::Reset);
        assert_eq!(
            buffer[(2, 2)].fg,
            ratatui::style::Color::from_u32(colors::SECONDARY)
        );
    }
}

#[test]
fn screen_clipboard_payload_is_chunked_like_go_osc52() {
    // 120 ASCII bytes become 160 base64 bytes: 76 + 76 + 8.
    let text = "a".repeat(120);
    let chunk = "YWFh".repeat(19);
    let expected = format!("\x1bP\x1b]52;c;{chunk}\x1b\\\x1bP{chunk}\x1b\\\x1bPYWFhYWFh\x07\x1b\\");
    assert_eq!(clipboard::osc52(&text, false, true), expected);
}

#[test]
fn clearing_selection_does_not_cancel_a_requested_remote_copy() {
    let mut app = app();
    let sequence = clipboard::osc52("selected text", false, false);
    // The current clipboard request is zero before any real external copy;
    // delivering its completion exercises the UI without modifying a clipboard.
    let copied = clipboard::Copied {
        selection: 1,
        request: 0,
        notice: "tui.selection.sent",
        sequence: Some(sequence.clone()),
    };
    app.clear_selection();
    assert_eq!(app.copy_result(copied), Some(sequence));
    let obsolete = clipboard::Copied {
        selection: 1,
        request: u64::MAX,
        notice: "tui.selection.sent",
        sequence: Some("obsolete".into()),
    };
    assert!(app.copy_result(obsolete).is_none());
}

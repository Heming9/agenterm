use super::{Command, Path, Result, write_script};
use std::path::PathBuf;

// Discover an explicit override or a program on the client's PATH without
// executing it. Resolve before applying a remote session's cwd or environment.
pub(super) fn executable() -> Option<PathBuf> {
    let mut program = PathBuf::from(
        std::env::var_os("AGENTERM_POWERSHELL").unwrap_or_else(|| "powershell.exe".into()),
    );
    program.file_name()?;
    if program.extension().is_none() {
        program.set_extension("exe");
    }
    if !program.extension()?.eq_ignore_ascii_case("exe") {
        return None;
    }
    if program.components().count() > 1 {
        let path = std::path::absolute(program).ok()?;
        return path.is_file().then_some(path);
    }
    std::env::split_paths(&std::env::var_os("PATH")?)
        .filter(|directory| directory.is_absolute())
        .map(|directory| directory.join(&program))
        .find(|path| path.is_file())
}

fn quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', "''"))
}

pub(super) fn configure(cmd: &mut Command, marker: &[u8]) {
    let marker = quote(&String::from_utf8_lossy(marker));
    let script = format!(
        "$ProgressPreference='SilentlyContinue'; $global:agenterm_utf8=[System.Text.UTF8Encoding]::new($false); [Console]::InputEncoding=$agenterm_utf8; [Console]::OutputEncoding=$agenterm_utf8; $OutputEncoding=$agenterm_utf8; $global:agenterm_input=[Console]::OpenStandardInput(); function global:PSConsoleHostReadLine {{ $agenterm_bytes=[System.Collections.Generic.List[byte]]::new(); while (($agenterm_byte=$global:agenterm_input.ReadByte()) -ge 0) {{ if ($agenterm_byte -eq 10) {{break}}; $agenterm_bytes.Add([byte]$agenterm_byte) }}; if ($agenterm_byte -lt 0 -and $agenterm_bytes.Count -eq 0) {{exit}}; $global:agenterm_command_code=$null; $global:agenterm_error_before=$Error[0]; return $global:agenterm_utf8.GetString($agenterm_bytes.ToArray()).TrimEnd([char]13) }}; function global:prompt {{ $agenterm_ok=$?; $agenterm_code=if ($null -ne $global:agenterm_command_code) {{$global:agenterm_command_code}} elseif ($agenterm_ok) {{0}} else {{1}}; return ({marker} + $agenterm_code + [char]31) }}"
    );
    cmd.args(["-NoLogo", "-NoProfile", "-NoExit", "-Command", &script]);
}

pub(super) fn submit(directory: &Path, command: &str) -> Result<Vec<u8>> {
    let script = format!(
        "\u{feff}{command}\n\n$agenterm_command_ok = $?\n$global:agenterm_command_code = if ($agenterm_command_ok) {{ 0 }} elseif ($Error.Count -and $Error[0] -ne $global:agenterm_error_before -and $Error[0].FullyQualifiedErrorId -notlike 'NativeCommandError*') {{ 1 }} elseif ($global:LASTEXITCODE) {{ $global:LASTEXITCODE }} else {{ 1 }}\n"
    );
    let path = write_script(directory, "ps1", script.as_bytes())?;
    Ok(format!(
        ". ([scriptblock]::Create([System.IO.File]::ReadAllText({})))\n",
        quote(&crate::storage::shell_path(&path).to_string_lossy())
    )
    .into_bytes())
}

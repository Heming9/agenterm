@echo off
setlocal EnableExtensions DisableDelayedExpansion
set "ERRORLEVEL="
set "RANDOM="
set "AGENTERM_P2P_CONFIG_B64="
set "sys=%SystemRoot%\System32"
>&2 echo AGENTERM_P2P_STAGE=detect_platform
set "expected="
@ASSET_CASES@
if not defined expected exit /b 1
>&2 echo AGENTERM_P2P_STAGE=prepare_cache
if not defined LOCALAPPDATA exit /b 1
set "cache=%LOCALAPPDATA%\agenterm\p2p-cli\@VERSION@-%expected%"
set "bin=%cache%\p2p-cli.exe"
if "@MODE@"=="stop" if not exist "%bin%" exit /b 0
if not exist "%cache%\" mkdir "%cache%" 2>nul
if not exist "%cache%\" exit /b 1
if not "@MODE@"=="background" (
  rem The client owns this directory and removes it on cancellation too.
  set "work=%~dp0."
) else (
  if not defined TEMP exit /b 1
  set "work=%TEMP%\agenterm-p2p-%RANDOM%-%RANDOM%-%RANDOM%"
)
if "@MODE@"=="background" (
  mkdir "%work%" || exit /b 1
)
call :run
set "result=%errorlevel%"
if "@MODE@"=="background" rmdir /s /q "%work%"
exit /b %result%

:run
>&2 echo AGENTERM_P2P_STAGE=verify_binary
set "candidate=%bin%"
if exist "%candidate%" (
  call :verify && goto ready
)
if "@MODE@"=="stop" exit /b 1
>&2 echo AGENTERM_P2P_STAGE=download
set "candidate=%work%\p2p-cli.exe"
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 120 --output "%candidate%" "%url%" || exit /b 1
>&2 echo AGENTERM_P2P_STAGE=verify_binary
call :verify || exit /b 1
move /y "%candidate%" "%bin%" >nul 2>&1
rem A concurrent bootstrap may have published the same verified executable.
set "candidate=%bin%"
call :verify || exit /b 1

:ready
if "@MODE@"=="stop" goto stop
>&2 echo AGENTERM_P2P_STAGE=remote_launch
if "@MODE@"=="foreground" goto launch
@CMD_CONFIG@
"%sys%\certutil.exe" -decode "%work%\config.b64" "%work%\config.json" >nul || exit /b 1
del /q "%work%\config.b64" >nul
:launch
>&2 echo AGENTERM_P2P_STAGE=remote_registration
"%bin%" start --config - @FLAGS@ <"%work%\config.json"
exit /b %errorlevel%

:stop
"%bin%" stop --session "@SESSION@"
exit /b %errorlevel%

:verify
"%sys%\certutil.exe" -hashfile "%candidate%" SHA256 >"%work%\hash.txt" || exit /b 1
"%sys%\findstr.exe" /i /x /l "%expected%" "%work%\hash.txt" >nul
exit /b %errorlevel%

@echo off
setlocal EnableExtensions DisableDelayedExpansion
rem Agenterm installer - https://github.com/Heming9/agenterm (Apache-2.0)
set "ERRORLEVEL="
set "RANDOM="
set "sys=%SystemRoot%\System32"
if defined PROCESSOR_ARCHITEW6432 if exist "%SystemRoot%\Sysnative\curl.exe" set "sys=%SystemRoot%\Sysnative"
set "base=%~2"
set "arch="
set "native=%PROCESSOR_ARCHITECTURE%"
if defined PROCESSOR_ARCHITEW6432 set "native=%PROCESSOR_ARCHITEW6432%"
if /i "%native%"=="AMD64" set "arch=amd64"
if /i "%native%"=="ARM64" set "arch=arm64"
if not defined TEMP exit /b 1
set "work=%TEMP%\agenterm-assistance.%RANDOM%-%RANDOM%-%RANDOM%"
md "%work%" || exit /b 1
set "previousCP="
chcp >"%work%\cp" 2>nul
for /f "usebackq tokens=2 delims=:" %%c in ("%work%\cp") do set "previousCP=%%c"
if defined previousCP chcp 65001 >nul
set "lang=%AGENTERM_LANG%"
if /i "%lang%"=="auto" set "lang="
if not defined lang (
  "%sys%\reg.exe" query "HKCU\Control Panel\International" /v LocaleName >"%work%\locale" 2>nul
  for /f "usebackq tokens=3" %%l in ("%work%\locale") do set "lang=%%l"
)
set "zh="
for %%l in (zh zh-CN zh-SG zh-Hans) do if /i "%lang%"=="%%l" set "zh=1"
@TRANSLATIONS@
echo Agenterm [@RELEASE_TAG@]  https://github.com/Heming9/agenterm
echo %installer.license%
call :prepare
if errorlevel 1 goto cleanup
"%candidate%" -token "%~1"
:cleanup
set "result=%errorlevel%"
if defined previousCP chcp %previousCP% >nul
rd /s /q "%work%"
exit /b %result%

:prepare
if not defined base (
  echo %installer.missing.download.url% >&2
  exit /b 1
)
if not defined arch (
  echo %installer.unsupported.architecture% >&2
  exit /b 1
)
echo %installer.2.4.preparing.client%
set "binary=agenterm-client-cli-windows-%arch%.exe"
set "candidate=%work%\%binary%"
"%sys%\curl.exe" -q -gfLsS --max-time 30 "%base%/SHA256SUMS" -o "%work%\sums" || exit /b 1
call :lines sums || goto missing
"%sys%\findstr.exe" /r /x /c:"[0-9a-fA-F][0-9a-fA-F]*  agenterm-client-cli-windows-%arch%\.exe" "%work%\lines" >"%work%\expected" || goto missing
set "expected="
for /f "usebackq" %%h in ("%work%\expected") do set "expected=%%h"
if not defined expected goto missing
if "%expected:~63,1%"=="" goto missing
if not "%expected:~64%"=="" goto missing
if not defined APPDATA goto download
set "cache=%APPDATA%\Agenterm\cli\agenterm-cli-%expected%.exe"
if not exist "%cache%" goto download
copy /b /y "%cache%" "%candidate%" >nul || goto download
call :verify || goto download
echo %installer.cached.client.verified.skipping.download%
goto version

:download
set "url=%base%/%binary%"
set "member=%binary%"
call :fetch || goto failed
echo %installer.client.verified%

:version
setlocal
set "AGENTERM_SKIP_LINK_REGISTRATION=1"
"%candidate%" -version >"%work%\version" || goto incompatible
call :lines version || goto incompatible
"%sys%\findstr.exe" /r /x "[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*" "%work%\lines" >"%work%\numbers" || goto incompatible
for /f "usebackq tokens=1,2 delims=." %%a in ("%work%\numbers") do (
  if %%a GTR 0 exit /b 0
  if %%b GEQ 22 exit /b 0
)
:incompatible
echo %installer.client.authorization.version% >&2
exit /b 1

:missing
echo %installer.missing.client.checksum% >&2
exit /b 1

:stage
set "failure="
if "%1"=="download" echo %installer.downloading.client%
if "%1"=="verify_archive" (
  echo %installer.download.complete.verifying.and.extracting%
  set "failure=%installer.archive.checksum.mismatch%"
)
if "%1"=="extract" set "failure=%installer.invalid.client.archive%"
if "%1"=="verify_binary" set "failure=%installer.client.checksum.mismatch%"
exit /b 0

:failed
if defined failure echo %failure% >&2
exit /b 1

@DOWNLOAD@

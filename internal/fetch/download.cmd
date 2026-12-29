:fetch
call :stage download
if not exist "%sys%\tar.exe" goto raw
call :probe || goto raw
set "archiveURL=%url:~0,-4%.tar.gz"
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 180 "%archiveURL%" -o "%work%\download.tar.gz" || exit /b 1
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 30 "%archiveURL%.sha256" -o "%work%\archive.sha256" || exit /b 1
call :stage verify_archive
call :verifyArchive || exit /b 1
call :stage extract
call :extract download.tar.gz %member% >"%candidate%" || exit /b 1
goto verifyDownload

:raw
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 180 "%url%" -o "%candidate%" || exit /b 1

:verifyDownload
call :stage verify_binary
goto verify

:probe
rem The probe has one file named test. Use the same decoder as the real download.
>"%work%\probe.b64" echo H4sIAAAAAAAC/ytJLS5hoDEwAAIzExMwDQToNBAYIrFB4mZmxmYMCgYMdAClxSWJRUArGUYmqGAYBaNgFIyCUTASAQDt9tTsAAgAAA==
"%sys%\certutil.exe" -decode "%work%\probe.b64" "%work%\probe.tar.gz" >nul 2>&1 || exit /b 1
call :extract probe.tar.gz test >nul 2>&1
exit /b %errorlevel%

:extract
rem Restrict any external decoder lookup to the system directory.
setlocal
set "PATH=%sys%"
pushd "%sys%" || exit /b 1
"%sys%\tar.exe" -xzOf "%work%\%1" "%2"
set "rc=%errorlevel%"
popd
exit /b %rc%

:verifyArchive
rem Scope the temporary archive digest so the original EXE pin always survives.
setlocal
set "candidate=%work%\download.tar.gz"
call :lines archive.sha256 || exit /b 1
"%sys%\findstr.exe" /r /x "[0-9a-fA-F][0-9a-fA-F]*" <"%work%\lines" >"%work%\digest" || exit /b 1
set "expected="
for /f "usebackq" %%h in ("%work%\digest") do set "expected=%%h"
if not defined expected exit /b 1
if "%expected:~63,1%"=="" exit /b 1
if not "%expected:~64%"=="" exit /b 1

:verify
"%sys%\certutil.exe" -hashfile "%candidate%" SHA256 >"%work%\hash" || exit /b 1
"%sys%\findstr.exe" /i /x /l "%expected%" <"%work%\hash" >nul
exit /b %errorlevel%

:lines
rem FINDSTR /X expects CRLF. Only copy candidate lines as data through
rem FOR variables, with delayed expansion off and no CALL or shell pipe.
rem CMD opens redirected paths as Unicode; FINDSTR filename arguments use ANSI.
"%sys%\findstr.exe" /r /b "[0-9a-fA-F]" <"%work%\%1" >"%work%\candidates" || exit /b 1
(for /f "usebackq delims=" %%l in ("%work%\candidates") do @echo %%l) >"%work%\lines"
exit /b 0

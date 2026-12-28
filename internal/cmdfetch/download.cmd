:fetch
call :stage download
if not exist "%sys%\tar.exe" goto raw
set "format=tar.xz"
call :probe tar.xz && goto compressed
set "format=zip"
call :probe zip || goto raw

:compressed
set "archiveURL=%url:~0,-4%.%format%"
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 180 "%archiveURL%" -o "%work%\download.%format%" || exit /b 1
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 30 "%archiveURL%.sha256" -o "%work%\archive.sha256" || exit /b 1
call :stage verify_archive
call :verifyArchive || exit /b 1
call :stage extract
call :extract download.%format% %member% >"%candidate%" || exit /b 1
goto verifyDownload

:raw
"%sys%\curl.exe" -q -gfLsS --connect-timeout 10 --max-time 180 "%url%" -o "%candidate%" || exit /b 1

:verifyDownload
call :stage verify_binary
goto verify

:probe
rem Both fixtures contain a single file called test. Exercise the real decoder.
if "%1"=="tar.xz" >"%work%\probe.b64" echo /Td6WFoAAATm1rRGAgAhARYAAAB0L+Wj4Cf/AFhdADoZSs4bsPsKzEtLq5zZFAnOLfSQxBfCQBOX8EmrHxPyKJbS1ifPx4slZgNX5GdRqhEuy5aSsVvO72MU0TdvQWv39o4nCNnPvWnUx19QIyqWQZat6Fl0KgAAhieET5tnKRUAAXSAUAAAADokDSmxxGf7AgAAAAAEWVo=
if "%1"=="zip" >"%work%\probe.b64" echo UEsDBBQAAAAIAFGZnF2DFtyMAwAAAAEAAAAEAAAAdGVzdKsAAFBLAQIUAxQAAAAIAFGZnF2DFtyMAwAAAAEAAAAEAAAAAAAAAAAAAACAAQAAAAB0ZXN0UEsFBgAAAAABAAEAMgAAACUAAAAAAA==
"%sys%\certutil.exe" -decode "%work%\probe.b64" "%work%\probe.%1" >nul 2>&1 || exit /b 1
call :extract probe.%1 test >nul 2>&1
exit /b %errorlevel%

:extract
rem Some bsdtar builds try an external xz. Keep its search in System32.
setlocal
set "PATH=%sys%"
pushd "%sys%" || exit /b 1
"%sys%\tar.exe" -xOf "%work%\%1" "%2"
set "rc=%errorlevel%"
popd
exit /b %rc%

:verifyArchive
rem Scope the temporary archive digest so the original EXE pin always survives.
setlocal
set "candidate=%work%\download.%format%"
call :lines archive.sha256 || exit /b 1
"%sys%\findstr.exe" /r /x "[0-9a-fA-F][0-9a-fA-F]*" "%work%\lines" >"%work%\digest" || exit /b 1
set "expected="
for /f "usebackq" %%h in ("%work%\digest") do set "expected=%%h"
if not defined expected exit /b 1
if "%expected:~63,1%"=="" exit /b 1
if not "%expected:~64%"=="" exit /b 1

:verify
"%sys%\certutil.exe" -hashfile "%candidate%" SHA256 >"%work%\hash" || exit /b 1
"%sys%\findstr.exe" /i /x /l "%expected%" "%work%\hash" >nul
exit /b %errorlevel%

:lines
rem FINDSTR /X expects CRLF. Only copy candidate lines as data through
rem FOR variables, with delayed expansion off and no CALL or shell pipe.
"%sys%\findstr.exe" /r /b "[0-9a-fA-F]" "%work%\%1" >"%work%\candidates" || exit /b 1
(for /f "usebackq delims=" %%l in ("%work%\candidates") do @echo %%l) >"%work%\lines"
exit /b 0

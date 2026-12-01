@echo off
setlocal
set "BASE=%~dp0"
if "%BASE:~-1%"=="\" set "BASE=%BASE:~0,-1%"

powershell -NoProfile -Command "try { Invoke-WebRequest -Uri 'http://127.0.0.1:48099/api/health' -TimeoutSec 1 -UseBasicParsing | Out-Null; exit 0 } catch { exit 1 }"
if errorlevel 1 (
    if exist "%BASE%\Studio\tvtclipstudio.exe" (
        start "" "%BASE%\Studio\tvtclipstudio.exe" --standalone --port 48099 --open
    ) else (
        echo Studio\tvtclipstudio.exe not found. Run Setup_TVTClipStudio.bat (or src\server\build_server.bat) first.
        pause
    )
) else (
    start "" "msedge.exe" --app=http://127.0.0.1:48099/?instance=1 --new-window --window-size=1520,960 --user-data-dir="%BASE%\Temp\EdgeProfile"
)

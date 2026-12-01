@echo off
setlocal
set "REPO_ROOT=%~dp0"
if "%REPO_ROOT:~-1%"=="\" set "REPO_ROOT=%REPO_ROOT:~0,-1%"
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%REPO_ROOT%\scripts\install.ps1" -Uninstall %*
set "ERR=%ERRORLEVEL%"
if "%~1"=="" pause
exit /b %ERR%

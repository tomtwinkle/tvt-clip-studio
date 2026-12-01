@echo off
setlocal
cd /d "%~dp0"
set "TEST_EXE=%TEMP%\tvtclipstudio_plugin_test.exe"
if exist "%TEST_EXE%" del /Q "%TEST_EXE%" >NUL 2>&1

echo Compiling TVTClipStudio_test.cpp...
g++ -O2 -std=c++20 -Wall -Wextra -Wno-unused-parameter -DUNICODE -D_UNICODE -static -static-libgcc -static-libstdc++ TVTClipStudio_test.cpp -o "%TEST_EXE%" -lwinhttp -lws2_32 -lshell32 -lole32 -lshlwapi
if errorlevel 1 (
    echo TEST BUILD FAILED!
    exit /b 1
)

echo Running %TEST_EXE%...
"%TEST_EXE%"
set "RC=%ERRORLEVEL%"
del /Q "%TEST_EXE%" >NUL 2>&1
exit /b %RC%

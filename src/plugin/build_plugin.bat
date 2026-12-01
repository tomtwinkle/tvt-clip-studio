@echo off
setlocal
cd /d "%~dp0"
if not exist ..\..\dist mkdir ..\..\dist
echo Building TVTClipStudio.tvtp (x64, static MinGW)...
g++ -O3 -std=c++20 -s -Wall -Wextra -Wno-unused-parameter -shared -DUNICODE -D_UNICODE -static -static-libgcc -static-libstdc++ TVTClipStudio.cpp -o ..\..\dist\TVTClipStudio.tvtp -lwinhttp -lws2_32 -lshell32 -lole32 -lshlwapi
if errorlevel 1 (
    echo BUILD FAILED!
    exit /b 1
)
echo Build succeeded: ..\..\dist\TVTClipStudio.tvtp
objdump -p ..\..\dist\TVTClipStudio.tvtp | findstr /R /C:"DLL Name:" /C:"TVTGet" /C:"TVTInit" /C:"TVTFin"

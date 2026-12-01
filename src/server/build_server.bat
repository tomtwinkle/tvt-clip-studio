@echo off
setlocal
cd /d "%~dp0"
set "GOOS=windows"
set "GOARCH=amd64"
set "CGO_ENABLED=0"
set "GOTOOLCHAIN=auto"

if not exist ..\..\dist mkdir ..\..\dist
echo Building tvtclipstudio.exe (Pure Go, CGO_ENABLED=0)...
go vet ./...
if errorlevel 1 (
    echo GO VET FAILED!
    exit /b 1
)
go build -trimpath -ldflags="-s -w -H=windowsgui" -o ..\..\dist\tvtclipstudio.exe .
if errorlevel 1 (
    echo BUILD FAILED!
    exit /b 1
)
echo Build succeeded: ..\..\dist\tvtclipstudio.exe
go version -m ..\..\dist\tvtclipstudio.exe | findstr /R /C:"go1\." /C:"CGO_ENABLED=" /C:"GOOS=" /C:"GOARCH="

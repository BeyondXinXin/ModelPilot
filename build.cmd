@echo off
setlocal

if not defined GO_EXE set "GO_EXE=go"
if exist "%GO_EXE%" goto go_found
where %GO_EXE% >nul 2>nul
if not errorlevel 1 goto go_found
echo Go not found. Install Go or set GO_EXE to the full path of go.exe.
exit /b 1

:go_found

if not exist assets\modelpilot.ico "%GO_EXE%" run .\cmd\makeicon
if errorlevel 1 exit /b 1

"%GO_EXE%" run github.com/akavel/rsrc@v0.10.2 -arch amd64 -manifest assets\modelpilot.exe.manifest -ico assets\modelpilot.ico -o cmd\modelpilot\rsrc_windows_amd64.syso
if errorlevel 1 exit /b 1

"%GO_EXE%" build -trimpath -ldflags="-H windowsgui -s -w" -o ModelPilot.exe .\cmd\modelpilot
if errorlevel 1 exit /b 1

echo Built: %CD%\ModelPilot.exe

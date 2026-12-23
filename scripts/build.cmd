@echo off
rem Builds agentbus for every system into dist\. Needs Go.
cd /d "%~dp0.." && set CGO_ENABLED=0&& for %%t in ("windows amd64 windows .exe" "linux amd64 linux" "linux arm64 linux" "darwin arm64 macos" "darwin amd64 macos") do for /f "tokens=1-4" %%a in (%%t) do (set GOOS=%%a&& set GOARCH=%%b&& go build -trimpath -ldflags "-s -w" -o dist\agentbus-%%c-%%b%%d ./src && echo dist\agentbus-%%c-%%b%%d || exit /b 1)

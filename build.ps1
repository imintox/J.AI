# Builds J.AI.exe and the J.AI-Setup.exe installer into .\dist (needs Go 1.24+)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
$env:GOOS = "windows"; $env:GOARCH = "amd64"
New-Item -ItemType Directory -Force dist, installer\payload | Out-Null
go mod tidy  # fetches the WebView2 window library the first time
go build -trimpath -ldflags "-H windowsgui -s -w" -o dist\J.AI.exe .
Copy-Item dist\J.AI.exe installer\payload\J.AI.exe -Force
Push-Location installer
go build -trimpath -ldflags "-H windowsgui -s -w" -o ..\dist\J.AI-Setup.exe .
Pop-Location
Write-Host "Built dist\J.AI.exe and dist\J.AI-Setup.exe"

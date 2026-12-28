$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64
if ($LASTEXITCODE -ne 0) { throw "Windows resource generation failed" }
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
go mod verify
if ($LASTEXITCODE -ne 0) { throw "Dependency verification failed" }
go build -trimpath -buildvcs=false -ldflags="-s -w -H windowsgui" -o Fleet.exe .
if ($LASTEXITCODE -ne 0) { throw "Windows build failed" }
Get-FileHash -Algorithm SHA256 Fleet.exe

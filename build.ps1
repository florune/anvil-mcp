<#
.SYNOPSIS
  Builds anvil-mcp.exe into .\bin with the version stamped in.
.DESCRIPTION
  With zig installed (winget install zig.zig), the build enables cgo and
  includes the tree-sitter syntax engine (precise outlines/symbols for
  C, C++, C#, Java, JS/TS, Python, Rust, PHP, Vue). Without zig it builds
  the pure-Go variant and says so.
.EXAMPLE
  .\build.ps1                 # version from git describe, or "dev"
  .\build.ps1 -Version 0.3.0
  .\build.ps1 -Test           # run vet + tests first (in the same cgo mode)
  .\build.ps1 -NoCgo          # force the pure-Go build
#>
param(
    [string]$Version = "",
    [switch]$Test,
    [switch]$NoCgo
)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

if (-not $Version) {
    $Version = (git describe --tags --always --dirty 2>$null)
    if (-not $Version) { $Version = "dev" }
}

# Locate zig for cgo (PATH first, then the winget alias directory).
$zig = $null
if (-not $NoCgo) {
    $cmd = Get-Command zig -ErrorAction SilentlyContinue
    if ($cmd) { $zig = $cmd.Source }
    elseif (Test-Path "$env:LOCALAPPDATA\Microsoft\WinGet\Links\zig.exe") { $zig = "$env:LOCALAPPDATA\Microsoft\WinGet\Links\zig.exe" }
}
$ldflags = "-s -w -X main.version=$Version"
if ($zig) {
    $zigPath = $zig -replace '\\', '/'
    $env:CGO_ENABLED = "1"
    $env:CC = "$zigPath cc -target x86_64-windows-gnu"
    $env:CXX = "$zigPath c++ -target x86_64-windows-gnu"
    $ldflags += " -extldflags=-static"
    Write-Host "syntax engine: tree-sitter (cgo via $zig)"
} else {
    $env:CGO_ENABLED = "0"
    Write-Host "syntax engine: heuristic (zig not found or -NoCgo; install with: winget install zig.zig)"
}

if ($Test) {
    go vet ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}

New-Item -ItemType Directory -Force bin | Out-Null
$out = "bin\anvil-mcp.exe"

# A running MCP client keeps the exe locked. Windows still allows renaming a
# running exe, so move it aside; clients pick up the new build on restart.
# Old copies that are no longer running can be deleted; running ones stay.
Get-ChildItem bin -Filter "anvil-mcp.exe.old*" -ErrorAction SilentlyContinue |
    ForEach-Object { Remove-Item $_.FullName -Force -ErrorAction SilentlyContinue }
if (Test-Path $out) {
    try {
        [IO.File]::OpenWrite((Resolve-Path $out)).Close()
    } catch {
        $aside = "$out.old-" + (Get-Date -Format "yyyyMMddHHmmss")
        Move-Item $out $aside -Force
        Write-Host "existing exe is in use; moved it to $aside (restart the MCP server to load the new build)"
    }
}
go build -trimpath -ldflags $ldflags -o $out ./cmd/anvil-mcp
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$hash = (Get-FileHash $out -Algorithm SHA256).Hash.ToLower()
"$hash  anvil-mcp.exe" | Set-Content -Encoding ascii "bin\anvil-mcp.exe.sha256"
$size = [math]::Round((Get-Item $out).Length / 1MB, 2)
Write-Host "built $out ($size MB) version=$Version sha256=$hash"

param(
    [switch]$Install
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $MyInvocation.MyCommand.Path

Write-Host "==> Building Web UI (TypeScript + React + Vite)..." -ForegroundColor Cyan
Push-Location (Join-Path $Root "web")
try {
    if (-not (Test-Path "node_modules")) {
        npm install --no-audit --no-fund
    }
    npm run build
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

Write-Host "==> Building single-binary agent-chat.exe (go:embed, CGO_ENABLED=0)..." -ForegroundColor Cyan
Push-Location $Root
try {
    $env:CGO_ENABLED = "0"
    $outExe = Join-Path $Root "agent-chat.exe"
    go build -trimpath -ldflags="-s -w" -o $outExe ./cmd/agent-chat
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    $sizeMB = [Math]::Round((Get-Item $outExe).Length / 1MB, 2)
    Write-Host "==> Done! agent-chat.exe ($sizeMB MB)" -ForegroundColor Green
    if ($Install) {
        Write-Host "==> Installing binary, MCP servers, and /groupchat across harnesses..." -ForegroundColor Cyan
        & $outExe install
    }
} finally {
    Pop-Location
}

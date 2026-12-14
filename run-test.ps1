param(
    [switch]$NoBot,
    [string]$EnvFile = ".env"
)

$ErrorActionPreference = "Stop"
$DiscordRoot = $PSScriptRoot
$BinPath = Join-Path $DiscordRoot "bin\huntme-discord-test.exe"

Push-Location $DiscordRoot
try {
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $BinPath) | Out-Null
    Write-Host "Building huntme-discord test binary..." -ForegroundColor Cyan
    $env:CGO_ENABLED = "0"
    go build -o $BinPath ./cmd/huntme-discord
    if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }

    $argsList = @("-env", $EnvFile, "-debug-only")
    if ($NoBot) {
        $argsList += "-no-bot"
    }

    Write-Host "Starting huntme-discord in DEBUG-ONLY mode (ALL webhooks -> DEBUG_URL, pings suppressed, DB -> ./huntme-discord-test.db)..." -ForegroundColor Yellow
    & $BinPath @argsList
} finally {
    Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}

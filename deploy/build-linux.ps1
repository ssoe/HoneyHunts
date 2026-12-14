param(
    [string]$OutArchive = "$PSScriptRoot\..\dist\huntme-discord-linux-amd64.tar.gz"
)

$ErrorActionPreference = "Stop"
$DiscordRoot = (Resolve-Path "$PSScriptRoot\..").Path
$DistDir = Split-Path -Parent $OutArchive
$StageDir = Join-Path $DistDir "stage"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    $env:Path = "C:\Program Files\Go\bin;" + $env:Path
}

Write-Host "==> [1/4] Running Go unit tests (CGO_ENABLED=0)..."
Push-Location $DiscordRoot
try {
    $env:CGO_ENABLED = "0"
    go test ./...
    if ($LASTEXITCODE -ne 0) { throw "Go tests failed with exit code $LASTEXITCODE" }

    Write-Host "==> [2/4] Cross-compiling stripped static Linux amd64 binary..."
    $env:GOOS = "linux"
    $env:GOARCH = "amd64"
    if (Test-Path $StageDir) { Remove-Item -Recurse -Force $StageDir }
    New-Item -ItemType Directory -Force -Path (Join-Path $StageDir "data") | Out-Null
    New-Item -ItemType Directory -Force -Path (Join-Path $StageDir "assets\maps") | Out-Null
    New-Item -ItemType Directory -Force -Path (Join-Path $StageDir "deploy") | Out-Null

    go build -trimpath -ldflags="-s -w" -o (Join-Path $StageDir "huntme-discord") .\cmd\huntme-discord
    if ($LASTEXITCODE -ne 0) { throw "Go Linux cross-compile failed with exit code $LASTEXITCODE" }
}
finally {
    Pop-Location
    Remove-Item Env:\GOOS, Env:\GOARCH, Env:\CGO_ENABLED -ErrorAction SilentlyContinue
}

Write-Host "==> [3/4] Copying seed JSONs, clean zone maps, and Linux deploy scripts (LF normalized)..."
Copy-Item -Force (Join-Path $DiscordRoot "data\*.json") (Join-Path $StageDir "data\")
Copy-Item -Force (Join-Path $DiscordRoot "assets\maps\*.jpg") (Join-Path $StageDir "assets\maps\")

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$deployFiles = @(
    @{ Src = (Join-Path $DiscordRoot "deploy\huntme-discord.service"); Dst = (Join-Path $StageDir "deploy\huntme-discord.service") },
    @{ Src = (Join-Path $DiscordRoot "deploy\install-debian.sh");      Dst = (Join-Path $StageDir "deploy\install-debian.sh") },
    @{ Src = (Join-Path $DiscordRoot "deploy\update-from-tarball.sh"); Dst = (Join-Path $StageDir "deploy\update-from-tarball.sh") },
    @{ Src = (Join-Path $DiscordRoot ".env.example");                  Dst = (Join-Path $StageDir "deploy\.env.example") }
)
foreach ($entry in $deployFiles) {
    $text = [System.IO.File]::ReadAllText($entry.Src).Replace("`r`n", "`n")
    [System.IO.File]::WriteAllText($entry.Dst, $text, $utf8NoBom)
}

Write-Host "==> [4/4] Creating release archive: $OutArchive"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null
if (Test-Path $OutArchive) { Remove-Item -Force $OutArchive }
tar -czf $OutArchive -C $StageDir .
if ($LASTEXITCODE -ne 0) { throw "tar archive creation failed" }

Remove-Item -Recurse -Force $StageDir

# Also place an LF-normalized copy of update-from-tarball.sh right next to the tarball for one-step VPS updates
$updaterText = [System.IO.File]::ReadAllText((Join-Path $DiscordRoot "deploy\update-from-tarball.sh")).Replace("`r`n", "`n")
[System.IO.File]::WriteAllText((Join-Path $DistDir "update-from-tarball.sh"), $updaterText, $utf8NoBom)

$info = Get-Item $OutArchive
Write-Host ("Done! Built {0} ({1:N2} MB)" -f $info.FullName, ($info.Length / 1MB))

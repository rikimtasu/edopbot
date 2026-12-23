param(
    [Parameter(Mandatory = $true)]
    [string]$Version,

    [string]$OutDir = "release",

    [switch]$SkipTests
)

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $repoRoot
try {
    if (-not $SkipTests) {
        Write-Host "[1/4] Running unit tests..." -ForegroundColor Cyan
        go test ./internal/state/... ./internal/search/... ./internal/protocol/... ./internal/botrunner/... ./internal/replay/...
        if ($LASTEXITCODE -ne 0) {
            throw "go test failed with exit code $LASTEXITCODE"
        }
    }

    $targets = @(
        @{ Out = "edopbot.exe";     Pkg = "./cmd/bot" },
        @{ Out = "edopgui.exe";     Pkg = "./cmd/edopgui" },
        @{ Out = "deckopt.exe";     Pkg = "./cmd/deckopt" },
        @{ Out = "arena.exe";       Pkg = "./cmd/arena" },
        @{ Out = "indexer.exe";     Pkg = "./cmd/indexer" },
        @{ Out = "replayminer.exe"; Pkg = "./cmd/replayminer" },
        @{ Out = "puzzlebench.exe"; Pkg = "./cmd/puzzlebench" }
    )

    $stageDir = Join-Path $OutDir ("stage-" + $Version)
    if (Test-Path $stageDir) {
        Remove-Item -Recurse -Force $stageDir
    }
    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    New-Item -ItemType Directory -Force -Path $stageDir | Out-Null

    Write-Host ("[2/4] Building {0} Windows binaries for {1}..." -f $targets.Count, $Version) -ForegroundColor Cyan
    foreach ($t in $targets) {
        $outPath = Join-Path $stageDir $t.Out
        Write-Host ("  -> {0} ({1})" -f $t.Out, $t.Pkg)
        go build -trimpath -ldflags "-s -w" -o $outPath $t.Pkg
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed for $($t.Pkg)"
        }
    }

    foreach ($dataFile in @("card_overrides.json", "combo_book.json", "chokepoints.json")) {
        $dataSrc = Join-Path $repoRoot ("data\" + $dataFile)
        if (Test-Path $dataSrc) {
            $stageDataDir = Join-Path $stageDir "data"
            New-Item -ItemType Directory -Force -Path $stageDataDir | Out-Null
            Copy-Item -Path $dataSrc -Destination (Join-Path $stageDataDir $dataFile) -Force
        }
    }

    $zipName = "edopbot-$Version-windows-amd64.zip"
    $zipPath = Join-Path $OutDir $zipName
    if (Test-Path $zipPath) {
        Remove-Item -Force $zipPath
    }

    Write-Host "[3/4] Packaging $zipPath..." -ForegroundColor Cyan
    Compress-Archive -Path (Join-Path $stageDir "*") -DestinationPath $zipPath -CompressionLevel Optimal
    Remove-Item -Recurse -Force $stageDir

    Write-Host "[4/4] Generating SHA256 checksum..." -ForegroundColor Cyan
    $hash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    $shaPath = "$zipPath.sha256"
    "$hash  $zipName" | Set-Content -Path $shaPath -Encoding ASCII

    Write-Host ""
    Write-Host "Release package ready:" -ForegroundColor Green
    Write-Host ("  ZIP    : {0}" -f $zipPath)
    Write-Host ("  SHA256 : {0}  ({1})" -f $hash, $shaPath)
    Write-Host ""
    Write-Host "Publish command:" -ForegroundColor Yellow
    Write-Host ("  gh release create {0} --title ""{0}"" --notes ""Release {0}"" ""{1}"" ""{2}""" -f $Version, $zipPath, $shaPath)
}
finally {
    Pop-Location
}

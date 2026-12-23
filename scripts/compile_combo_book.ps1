param(
    [int]$Hands = 20,
    [int]$Depth = 6,
    [string]$OutPath = ".\data\combo_book.json"
)

$ErrorActionPreference = "Stop"

# Ensure MSYS2 MinGW/UCRT64 gcc is on PATH if not already present
if (-not (Get-Command gcc -ErrorAction SilentlyContinue)) {
    foreach ($dir in @("C:\msys64\ucrt64\bin", "C:\msys64\mingw64\bin")) {
        if (Test-Path $dir) {
            $env:PATH = "$dir;$env:PATH"
            break
        }
    }
}

$env:CGO_ENABLED = "1"
Write-Host "Rebuilding edopbot.exe, deckopt.exe, and puzzlebench.exe with CGO_ENABLED=1..." -ForegroundColor Cyan
go build -trimpath -ldflags="-s -w" -o .\bin\edopbot.exe .\cmd\bot
go build -trimpath -ldflags="-s -w" -o .\bin\deckopt.exe .\cmd\deckopt
go build -trimpath -ldflags="-s -w" -o .\bin\puzzlebench.exe .\cmd\puzzlebench

if (Test-Path $OutPath) {
    Remove-Item $OutPath -Force
}

$decks = @(
    ".\decks\starter_warrior.ydk",
    ".\decks\cyberse-combo-cyberse-combo_ocg_opt.ydk",
    ".\decks\elfnote_ocg_opt.ydk",
    ".\decks\maliss_ignister_ocg_opt.ydk",
    ".\decks\labrynth_ocg_opt.ydk",
    ".\decks\traptrix_ocg_opt.ydk",
    ".\decks\morganite_control_ocg.ydk",
    ".\decks\meta_tcg\unchained.ydk",
    ".\decks\meta_tcg\ryzeal-toon.ydk",
    ".\decks\meta_tcg\angelechy.ydk"
)

foreach ($deck in $decks) {
    if (-not (Test-Path $deck)) {
        Write-Warning "Skipping missing deck: $deck"
        continue
    }
    Write-Host "Compiling Turn-1 combo lines for $deck..." -ForegroundColor Yellow
    .\bin\deckopt.exe -deck $deck -compile-combos $OutPath -combo-hands $Hands -combo-depth $Depth
}

Write-Host "`nDone! Pre-compiled combo book saved to $OutPath" -ForegroundColor Green
Get-Item $OutPath | Format-Table Name, Length, LastWriteTime

param(
    [ValidateSet("train", "holdout", "quick")]
    [string]$Split = "train",

    [string]$CandidateConfig = ".\data\search_config.json",
    [string]$BaselineConfig = ".\data\search_config_v115_baseline.json",
    [string]$CandidateGBDT = "",
    [string]$BaselineGBDT = "none",
    [string]$Think = "400ms",
    [int]$Workers = 4,
    [int]$GamesPerArchetype = 8,
    [string]$Format = "ocg",
    [string]$GameTimeout = "90s",
    [string]$OutDir = ""
)

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$arenaExe = Join-Path $repoRoot "bin\arena.exe"
if (-not (Test-Path $arenaExe)) {
    Push-Location $repoRoot
    try {
        go build -o .\bin\arena.exe .\cmd\arena
        if ($LASTEXITCODE -ne 0) { throw "go build arena failed" }
    } finally { Pop-Location }
}

$trainDecks = @(
    @{ Name = "maliss";    Path = ".\decks\maliss_ocg_2027-01.ydk";                     Seed = 310100 },
    @{ Name = "cyberse";   Path = ".\decks\cyberse-combo-cyberse-combo_ocg_opt.ydk";    Seed = 310200 },
    @{ Name = "labrynth";  Path = ".\decks\labrynth_ocg_opt.ydk";                       Seed = 310300 },
    @{ Name = "traptrix";  Path = ".\decks\traptrix_ocg_opt.ydk";                       Seed = 310400 },
    @{ Name = "ryzeal";    Path = ".\decks\rivals\Ryzeal Hybrid (TCG).ydk";             Seed = 310500 },
    @{ Name = "unchained"; Path = ".\decks\rivals\Unchained Fiend (TCG).ydk";           Seed = 310600 }
)

$holdoutDecks = @(
    @{ Name = "elfnote";   Path = ".\decks\rivals\Elfnote Combo (OCG).ydk";             Seed = 420100 },
    @{ Name = "morganite"; Path = ".\decks\rivals\Morganite Stun (OCG).ydk";            Seed = 420200 },
    @{ Name = "mitsurugi"; Path = ".\decks\batch\mitsurugi-chaos-ritual.ydk";           Seed = 420300 },
    @{ Name = "yummy";     Path = ".\decks\batch\yummy.ydk";                            Seed = 420400 }
)

$quickDecks = @(
    @{ Name = "maliss";    Path = ".\decks\maliss_ocg_2027-01.ydk";                     Seed = 310100 },
    @{ Name = "traptrix";  Path = ".\decks\traptrix_ocg_opt.ydk";                       Seed = 310400 },
    @{ Name = "labrynth";  Path = ".\decks\labrynth_ocg_opt.ydk";                       Seed = 310300 }
)

$decks = switch ($Split) {
    "train"   { $trainDecks }
    "holdout" { $holdoutDecks }
    "quick"   { $quickDecks }
}

if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $stamp = Get-Date -Format "yyyyMMdd-HHmmss"
    $OutDir = Join-Path $repoRoot ("replay\eval_suite\" + $Split + "_" + $stamp)
}
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

$rows = @()
$allPairDeltas = @()
$totalW = 0
$totalL = 0
$totalD = 0

Write-Host "=== EDOPBot Phase 0 Eval Gate ($Split) | think=$Think | workers=$Workers | games/deck=$GamesPerArchetype ===" -ForegroundColor Cyan
Write-Host "  Candidate : $CandidateConfig (gbdt=$CandidateGBDT)"
Write-Host "  Baseline  : $BaselineConfig (gbdt=$BaselineGBDT)"
Write-Host ""

Push-Location $repoRoot
try {
    foreach ($d in $decks) {
        $logPath = Join-Path $OutDir ($d.Name + ".log")
        $args = @(
            "-deck-a", $d.Path,
            "-deck-b", $d.Path,
            "-config-a", $CandidateConfig,
            "-config-b", $BaselineConfig,
            "-games", "$GamesPerArchetype",
            "-paired",
            "-swap-first",
            "-think", $Think,
            "-workers", "$Workers",
            "-format", $Format,
            "-game-timeout", $GameTimeout,
            "-seed", "$($d.Seed)",
            "-replay-dir="
        )
        if (-not [string]::IsNullOrWhiteSpace($CandidateGBDT)) {
            $args += @("-gbdt-a", $CandidateGBDT)
        }
        if (-not [string]::IsNullOrWhiteSpace($BaselineGBDT)) {
            $args += @("-gbdt-b", $BaselineGBDT)
        }

        Write-Host ("Running {0,-12} ({1} paired games, seed={2})..." -f $d.Name, $GamesPerArchetype, $d.Seed) -ForegroundColor Yellow
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $output = & $arenaExe @args 2>&1 | Tee-Object -FilePath $logPath
        $exitCode = $LASTEXITCODE
        $ErrorActionPreference = $prevEAP
        if ($exitCode -ne 0) {
            throw "arena.exe exited with code $exitCode for $($d.Name); see $logPath"
        }
        $jsonLine = ($output | Where-Object { $_ -like "PAIRED_RESULT *" } | Select-Object -Last 1)
        if (-not $jsonLine) {
            throw "No PAIRED_RESULT line emitted for $($d.Name); see $logPath"
        }
        $parsed = ($jsonLine -replace "^PAIRED_RESULT\s+", "") | ConvertFrom-Json
        $totalW += [int]$parsed.wins_a
        $totalL += [int]$parsed.wins_b
        $totalD += [int]$parsed.draws
        foreach ($pd in $parsed.pair_deltas) {
            $allPairDeltas += [int]$pd
        }
        $rows += [pscustomobject]@{
            archetype     = $d.Name
            wins_a        = [int]$parsed.wins_a
            wins_b        = [int]$parsed.wins_b
            draws         = [int]$parsed.draws
            pair_sweeps_a = [int]$parsed.pair_sweeps_a
            pair_sweeps_b = [int]$parsed.pair_sweeps_b
            pair_splits   = [int]$parsed.pair_splits
            score_pct     = [math]::Round([double]$parsed.score_a * 100.0, 1)
        }
        Write-Host ("  -> {0,-12}: {1}W-{2}L-{3}D ({4:N1}%) | sweeps A={5} B={6} split={7}" -f `
            $d.Name, $parsed.wins_a, $parsed.wins_b, $parsed.draws, ([double]$parsed.score_a * 100.0), `
            $parsed.pair_sweeps_a, $parsed.pair_sweeps_b, $parsed.pair_splits)
    }
} finally {
    Pop-Location
}

$totalGames = $totalW + $totalL + $totalD
$scoreA = if ($totalGames -gt 0) { ($totalW + 0.5 * $totalD) / $totalGames } else { 0.5 }
$deltaPP = ($scoreA - 0.5) * 100.0

# 2000-sample paired-seed bootstrap 95% CI on percentage-point delta over 50%.
$rng = New-Object System.Random 20261228
$bootSamples = @()
$numPairs = $allPairDeltas.Count
if ($numPairs -gt 0) {
    for ($b = 0; $b -lt 2000; $b++) {
        $sum = 0.0
        for ($i = 0; $i -lt $numPairs; $i++) {
            $sum += $allPairDeltas[$rng.Next($numPairs)]
        }
        # Each pair has 2 games; delta in [-2, +2], so pp delta = (sum / (2*numPairs)) * 50.
        $bootSamples += ($sum / (2.0 * $numPairs)) * 50.0
    }
    $bootSamples = $bootSamples | Sort-Object
    $ciLow = [math]::Round($bootSamples[50], 2)
    $ciHigh = [math]::Round($bootSamples[1950], 2)
} else {
    $ciLow = 0.0
    $ciHigh = 0.0
}

$promoted = ($ciLow -gt 0.0) -or ($deltaPP -ge 3.0 -and $ciLow -ge 0.0)

$summary = [pscustomobject]@{
    split             = $Split
    think             = $Think
    workers           = $Workers
    candidate_config  = $CandidateConfig
    baseline_config   = $BaselineConfig
    candidate_gbdt    = $CandidateGBDT
    baseline_gbdt     = $BaselineGBDT
    total_games       = $totalGames
    wins_a            = $totalW
    wins_b            = $totalL
    draws             = $totalD
    score_pct         = [math]::Round($scoreA * 100.0, 2)
    delta_pp          = [math]::Round($deltaPP, 2)
    ci95_low_pp       = $ciLow
    ci95_high_pp      = $ciHigh
    promoted          = $promoted
    archetypes        = $rows
}
$summaryPath = Join-Path $OutDir "summary.json"
$summary | ConvertTo-Json -Depth 5 | Set-Content -Path $summaryPath -Encoding UTF8

Write-Host ""
Write-Host ("=== TOTAL ({0}): {1}W-{2}L-{3}D ({4:N1}% | {5:+0.00;-0.00;0.00} pp | 95% pair-boot CI [{6:+0.00;-0.00;0.00}, {7:+0.00;-0.00;0.00}] pp) ===" -f `
    $Split, $totalW, $totalL, $totalD, ($scoreA * 100.0), $deltaPP, $ciLow, $ciHigh) -ForegroundColor Green
Write-Host "Summary saved to: $summaryPath"

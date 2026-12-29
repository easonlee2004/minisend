# Run each variant in a separate process. The fixed-width experiment uses
# Go's build overlay so the public API and production defaults stay intact.
param([switch]$FixedTwo)
$ErrorActionPreference = 'Stop'
$oldBench = $env:MINISEND_BENCH
$env:MINISEND_BENCH = '1'
Push-Location $PSScriptRoot
try {
    $flags = @()
    if ($FixedTwo) {
        $source = (Resolve-Path ../scheduler.go).Path
        $content = [IO.File]::ReadAllText($source)
        $line = 'w.observe(f.Size, item.err != nil, time.Now())'
        if (!$content.Contains($line)) { throw 'Update the scheduler overlay before measuring' }
        $fixed = New-TemporaryFile
        $overlay = New-TemporaryFile
        [IO.File]::WriteAllText($fixed.FullName, $content.Replace($line, '// Keep the initial width of two.'))
        $mapping = @{Replace=@{$source=$fixed.FullName}} | ConvertTo-Json
        [IO.File]::WriteAllText($overlay.FullName, $mapping)
        $flags = @('-overlay', $overlay.FullName)
    }
    go test @flags -timeout 30m -run '^TestBatchBaseline$' -count=1 -v .
    if ($LASTEXITCODE) { throw 'Benchmark failed' }
} finally {
    if ($FixedTwo -and $null -ne $overlay) { Remove-Item -LiteralPath $overlay.FullName }
    if ($FixedTwo -and $null -ne $fixed) { Remove-Item -LiteralPath $fixed.FullName }
    $env:MINISEND_BENCH = $oldBench
    Pop-Location
}

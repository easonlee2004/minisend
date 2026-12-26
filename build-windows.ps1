# Build from a clean checkout, including the Vue assets embedded into the EXE.
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    Push-Location cmd/desktop/ui
    try {
        pnpm install --frozen-lockfile
        if ($LASTEXITCODE) { throw 'pnpm install failed' }
        pnpm test
        if ($LASTEXITCODE) { throw 'Vue tests failed' }
        pnpm build
        if ($LASTEXITCODE) { throw 'Vue build failed' }
    } finally {
        Pop-Location
    }
    go test -count=1 ./...
    if ($LASTEXITCODE) { throw 'Go tests failed' }
    go vet ./...
    if ($LASTEXITCODE) { throw 'Go vet failed' }
    New-Item -ItemType Directory -Force -Path dist | Out-Null
    go build -trimpath -tags production -ldflags '-s -w -H windowsgui' -o dist/MiniSend.exe ./cmd/desktop
    if ($LASTEXITCODE) { throw 'Desktop build failed' }
    go build -trimpath -o dist/minisend-cli.exe ./cmd/minisend
    if ($LASTEXITCODE) { throw 'CLI build failed' }
    Get-Item dist/MiniSend.exe, dist/minisend-cli.exe | Select-Object FullName, Length
} finally {
    Pop-Location
}

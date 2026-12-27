# Run before Gradle and after changing Go sources. Tools are pinned in mobile/go.mod.
$ErrorActionPreference = 'Stop'
Push-Location "$PSScriptRoot/../mobile"
$oldPath = $env:Path
$oldBin = $env:GOBIN
$oldNdk = $env:ANDROID_NDK_HOME
try {
    if (!$env:ANDROID_HOME -or !$env:JAVA_HOME) { throw 'Set ANDROID_HOME and JAVA_HOME first' }
    $env:ANDROID_NDK_HOME = "$env:ANDROID_HOME\ndk\28.2.13676358"
    if (!(Test-Path "$env:ANDROID_NDK_HOME/source.properties")) { throw 'Install Android NDK 28.2.13676358' }
    $env:GOBIN = "$PSScriptRoot\build\go-tools"
    $env:Path = "$env:GOBIN;$env:JAVA_HOME\bin;$oldPath"
    go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
    if ($LASTEXITCODE) { throw 'Installing Go tools failed' }
    New-Item -ItemType Directory -Force "$PSScriptRoot/app/libs" | Out-Null
    gomobile bind '-target=android/arm64,android/amd64' -androidapi 28 -o ../android/app/libs/minisend.aar .
    if ($LASTEXITCODE) { throw 'Building AAR failed' }
} finally {
    $env:Path = $oldPath
    $env:GOBIN = $oldBin
    $env:ANDROID_NDK_HOME = $oldNdk
    Pop-Location
}

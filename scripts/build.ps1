# Cross-compiles hostcog for every supported target into dist\.
#   scripts\build.ps1                         all targets
#   scripts\build.ps1 linux/arm64 windows/amd64
param([Parameter(ValueFromRemainingArguments = $true)][string[]]$Targets)
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

$version = $env:VERSION
if (-not $version) {
    # git writes to stderr when there are no commits yet; that mustn't stop the build.
    $ErrorActionPreference = 'Continue'
    $version = (git describe --tags --always --dirty 2>$null)
    $ErrorActionPreference = 'Stop'
    if (-not $version) { $version = 'dev' }
}
if (-not $Targets) {
    $Targets = @('linux/amd64', 'linux/arm64', 'linux/arm/7', 'linux/arm/6',
                 'windows/amd64', 'windows/arm64', 'darwin/amd64', 'darwin/arm64')
}

New-Item -ItemType Directory -Force dist | Out-Null
$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; GOARM = $env:GOARM; CGO_ENABLED = $env:CGO_ENABLED }
try {
    foreach ($t in $Targets) {
        $os, $arch, $arm = $t.Split('/')
        $name = "hostcog-$os-$arch"
        if ($arm) { $name += "v$arm" }
        if ($os -eq 'windows') { $name += '.exe' }
        Write-Host "building dist\$name"
        $env:GOOS = $os; $env:GOARCH = $arch; $env:GOARM = $arm; $env:CGO_ENABLED = '0'
        go build -trimpath -ldflags "-s -w -X sprockets.tech/hostcog/internal/app.Version=$version" -o "dist/$name" ./cmd/hostcog
        if ($LASTEXITCODE -ne 0) { throw "build failed for $t" }
    }
} finally {
    foreach ($k in $saved.Keys) { Set-Item "env:$k" $saved[$k] }
}

param(
    [ValidateSet("all", "windows", "linux", "macos")]
    [string]$Target = "all"
)

$ErrorActionPreference = "Stop"

$Root = Resolve-Path (Join-Path $PSScriptRoot "..")
Set-Location $Root
New-Item -ItemType Directory -Force -Path (Join-Path $Root "dist") | Out-Null

$savedCgo = $env:CGO_ENABLED
$savedGoos = $env:GOOS
$savedGoarch = $env:GOARCH

function Invoke-Build {
    param(
        [string]$Goos,
        [string]$Goarch,
        [string]$Output
    )
    $env:CGO_ENABLED = "0"
    $env:GOOS = $Goos
    $env:GOARCH = $Goarch
    Write-Host "go build -o $Output ./cmd/bot ($Goos/$Goarch)"
    & go build -o $Output ./cmd/bot
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed for $Goos/$Goarch (exit $LASTEXITCODE)"
    }
}

try {
    switch ($Target) {
        "windows" {
            Invoke-Build "windows" "amd64" "dist/algobot-windows-amd64.exe"
        }
        "linux" {
            Invoke-Build "linux" "amd64" "dist/algobot-linux-amd64"
        }
        "macos" {
            Invoke-Build "darwin" "amd64" "dist/algobot-darwin-amd64"
            Invoke-Build "darwin" "arm64" "dist/algobot-darwin-arm64"
        }
        "all" {
            Invoke-Build "linux" "amd64" "dist/algobot-linux-amd64"
            Invoke-Build "windows" "amd64" "dist/algobot-windows-amd64.exe"
            Invoke-Build "darwin" "amd64" "dist/algobot-darwin-amd64"
            Invoke-Build "darwin" "arm64" "dist/algobot-darwin-arm64"
        }
    }
}
finally {
    $env:CGO_ENABLED = $savedCgo
    $env:GOOS = $savedGoos
    $env:GOARCH = $savedGoarch
}

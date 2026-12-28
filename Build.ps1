$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$goPath = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
if (-not (Test-Path -LiteralPath $goPath)) {
    $goCommand = Get-Command go -ErrorAction Stop
    $goPath = $goCommand.Source
}
& $goPath test ./...
if ($LASTEXITCODE -ne 0) { throw 'Tests failed.' }
& $goPath test ./vendor/github.com/CoolkHz/muse-protocol-go/muse
if ($LASTEXITCODE -ne 0) { throw 'Media compatibility tests failed.' }
& $goPath vet ./...
if ($LASTEXITCODE -ne 0) { throw 'Static checks failed.' }
$nodeCommand = Get-Command node -ErrorAction SilentlyContinue
if ($nodeCommand) {
    & $nodeCommand.Source --test internal/webui/tests/app.test.cjs
    if ($LASTEXITCODE -ne 0) { throw 'Frontend behavior tests failed.' }
}
New-Item -ItemType Directory -Force -Path 'bin' | Out-Null
& $goPath build -trimpath -o 'bin\muse-local.exe' ./cmd/muse-local
if ($LASTEXITCODE -ne 0) { throw 'Build failed.' }
Write-Output 'Built bin\muse-local.exe'

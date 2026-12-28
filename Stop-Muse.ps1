param([int]$Port = 8317)

$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$baseURL = "http://127.0.0.1:$Port"
$health = $null
try { $health = Invoke-RestMethod -Uri "$baseURL/healthz" -TimeoutSec 2 } catch { }
if (-not $health -or $health.application -ne 'muse-local') {
    Write-Output "Muse Local is not running at $baseURL."
    exit 0
}
$binary = Join-Path $PSScriptRoot 'bin\muse-local.exe'
$panelURL = & $binary --listen "127.0.0.1:$Port" --data-dir (Join-Path $PSScriptRoot 'data') --print-url
if ($LASTEXITCODE -ne 0) { throw 'Could not load the local API key.' }
$localKey = [uri]::UnescapeDataString(([uri]$panelURL).Fragment.Substring(5))
Invoke-RestMethod -Uri "$baseURL/api/shutdown" -Method Post -Headers @{ Authorization = "Bearer $localKey" } -TimeoutSec 5 | Out-Null
Write-Output 'Muse Local is shutting down. Active upstream tasks may continue at the provider.'

param(
    [int]$Port = 8317,
    [string]$Proxy = $env:MUSE_PROXY,
    [switch]$NoBrowser
)

$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
if (-not $Proxy -and -not $env:HTTPS_PROXY -and -not $env:HTTP_PROXY -and -not $env:ALL_PROXY) {
    try {
        $internetSettings = Get-ItemProperty -LiteralPath 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings' -ErrorAction Stop
        if ($internetSettings.ProxyEnable -eq 1 -and $internetSettings.ProxyServer) {
            $systemProxy = [string]$internetSettings.ProxyServer
            $proxyScheme = 'http'
            if ($systemProxy.Contains('=')) {
                $proxyEntries = @{}
                foreach ($entry in $systemProxy.Split(';')) {
                    $parts = $entry.Split('=', 2)
                    if ($parts.Length -eq 2) { $proxyEntries[$parts[0].Trim()] = $parts[1].Trim() }
                }
                if ($proxyEntries['https']) { $systemProxy = $proxyEntries['https'] }
                elseif ($proxyEntries['http']) { $systemProxy = $proxyEntries['http'] }
                elseif ($proxyEntries['socks']) { $systemProxy = $proxyEntries['socks']; $proxyScheme = 'socks5' }
                else { $systemProxy = '' }
            }
            if ($systemProxy) {
                if (-not $systemProxy.Contains('://')) { $systemProxy = $proxyScheme + '://' + $systemProxy }
                $proxyURI = $null
                if ([uri]::TryCreate($systemProxy, [UriKind]::Absolute, [ref]$proxyURI) -and $proxyURI.Host -and $proxyURI.Scheme -in @('http', 'https', 'socks5', 'socks5h')) {
                    $Proxy = $systemProxy
                    Write-Output 'Using the existing Windows manual proxy for Muse.'
                }
            }
        }
    } catch { }
}
$binary = Join-Path $PSScriptRoot 'bin\muse-local.exe'
$goPath = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
if (-not (Test-Path -LiteralPath $goPath)) {
    $goCommand = Get-Command go -ErrorAction SilentlyContinue
    if ($goCommand) { $goPath = $goCommand.Source } else { $goPath = $null }
}
if (-not (Test-Path -LiteralPath $binary)) {
    if (-not $goPath) { throw 'Go is required to build the app. Install Go 1.24 or newer from https://go.dev/dl/ or use a prebuilt bin\muse-local.exe.' }
    New-Item -ItemType Directory -Force -Path (Join-Path $PSScriptRoot 'bin') | Out-Null
    & $goPath build -trimpath -o $binary ./cmd/muse-local
    if ($LASTEXITCODE -ne 0) { throw 'Build failed.' }
}
$arguments = @('--listen', "127.0.0.1:$Port", '--data-dir', (Join-Path $PSScriptRoot 'data'))
if ($Proxy) { $arguments += @('--proxy', $Proxy) }
$health = $null
try {
    $health = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/healthz" -TimeoutSec 2
} catch { }
if ($health -and $health.status -eq 'ok' -and $health.application -eq 'muse-local') {
    $panelURL = & $binary @arguments --print-url
    if ($LASTEXITCODE -ne 0) { throw 'Could not load the local API key.' }
    $fragment = ([uri]$panelURL).Fragment
    $localKey = [uri]::UnescapeDataString($fragment.Substring(5))
    try {
        $config = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/api/config" -Headers @{ Authorization = "Bearer $localKey" } -TimeoutSec 3
    } catch { throw 'This port is running Muse Local with another API key. Use the original data directory and environment, or choose another port.' }
    $expectedData = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot 'data'))
    if ($config.data_dir -ne $expectedData) { throw 'This port is using another data directory. Stop it or choose another port.' }
    if (-not $NoBrowser) { Start-Process $panelURL }
    Write-Output "Muse Local is already running at http://127.0.0.1:$Port/"
    exit 0
}
if (-not $NoBrowser) { $arguments += '--open' }
& $binary @arguments
exit $LASTEXITCODE

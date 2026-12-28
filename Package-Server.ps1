$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$goPath = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
if (-not (Test-Path -LiteralPath $goPath)) { $goPath = (Get-Command go -ErrorAction Stop).Source }
$oldOS = $env:GOOS
$oldArch = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
try {
    New-Item -ItemType Directory -Force -Path 'bin', 'dist' | Out-Null
    $env:GOOS = 'linux'
    $env:CGO_ENABLED = '0'
    foreach ($targetArch in @('amd64', 'arm64')) {
        $env:GOARCH = $targetArch
        & $goPath build -mod=vendor -trimpath -o "bin/muse-local-linux-$targetArch" ./cmd/muse-local
        if ($LASTEXITCODE -ne 0) { throw "Linux $targetArch build failed." }
    }
} finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
}
$archivePath = Join-Path $PSScriptRoot 'dist\Muse-Local-Server.zip'
$bundlePaths = @('cmd', 'internal', 'vendor', 'deploy', 'go.mod', 'go.sum', 'README.md', 'THIRD_PARTY_NOTICES.md', 'VENDOR_PATCHES.md', 'bin/muse-local-linux-amd64', 'bin/muse-local-linux-arm64')
Add-Type -AssemblyName System.IO.Compression.FileSystem
$archiveStream = [System.IO.File]::Open($archivePath, [System.IO.FileMode]::Create)
$archive = New-Object System.IO.Compression.ZipArchive($archiveStream, [System.IO.Compression.ZipArchiveMode]::Create)
try {
    foreach ($bundlePath in $bundlePaths) {
        $resolvedPath = Join-Path $PSScriptRoot $bundlePath
        $item = Get-Item -LiteralPath $resolvedPath
        $files = if ($item.PSIsContainer) { Get-ChildItem -LiteralPath $resolvedPath -Recurse -File } else { @($item) }
        foreach ($file in $files) {
            $entryName = $file.FullName.Substring($PSScriptRoot.Length).TrimStart([char[]]'\/').Replace('\', '/')
            [System.IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive, $file.FullName, $entryName, [System.IO.Compression.CompressionLevel]::Optimal) | Out-Null
        }
    }
} finally {
    $archive.Dispose()
    $archiveStream.Dispose()
}
Write-Output "Server package created at $archivePath"

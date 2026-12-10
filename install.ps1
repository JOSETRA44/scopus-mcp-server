# Install scopus-mcp on Windows from GitHub Releases.
#
#   irm https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.ps1 | iex
#
# Environment:
#   SCOPUS_MCP_VERSION      version to install, e.g. 0.1.0 (default: latest)
#   SCOPUS_MCP_INSTALL_DIR  target folder (default: %LOCALAPPDATA%\Programs\scopus-mcp)
#   SCOPUS_MCP_DOWNLOAD_BASE  mirror serving <base>/v<version>/<files> (needs SCOPUS_MCP_VERSION)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repo = 'JOSETRA44/scopus-mcp-server'
$installDir = if ($env:SCOPUS_MCP_INSTALL_DIR) { $env:SCOPUS_MCP_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\scopus-mcp' }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "Unsupported CPU architecture: $($env:PROCESSOR_ARCHITECTURE)" }
}

$version = $env:SCOPUS_MCP_VERSION
if (-not $version) {
    $resp = Invoke-WebRequest -Uri "https://github.com/$repo/releases/latest" -MaximumRedirection 0 -ErrorAction SilentlyContinue -UseBasicParsing
    $location = $resp.Headers.Location
    if (-not $location) {
        $location = (Invoke-WebRequest -Uri "https://github.com/$repo/releases/latest" -UseBasicParsing).BaseResponse.ResponseUri.AbsoluteUri
    }
    $version = ($location -split '/')[-1]
}
$version = $version.TrimStart('v')
if (-not $version -or $version -eq 'latest' -or $version -eq 'releases') { throw 'No published release found.' }

$archive = "scopus-mcp_${version}_windows_${arch}.zip"
$downloadBase = if ($env:SCOPUS_MCP_DOWNLOAD_BASE) { $env:SCOPUS_MCP_DOWNLOAD_BASE.TrimEnd('/') } else { "https://github.com/$repo/releases/download" }
$base = "$downloadBase/v$version"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("scopus-mcp-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading scopus-mcp $version for windows/$arch..."
    Invoke-WebRequest -Uri "$base/$archive" -OutFile (Join-Path $tmp $archive) -UseBasicParsing
    Invoke-WebRequest -Uri "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt') -UseBasicParsing

    $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { ($_ -split '\s+')[1] -eq $archive } | Select-Object -First 1
    if (-not $line) { throw "$archive is not listed in checksums.txt" }
    $expected = ($line -split '\s+')[0].ToLower()
    $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
    if ($expected -ne $actual) { throw "Checksum mismatch for $archive" }
    Write-Host 'Checksum verified.'

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath $tmp -Force
    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $target = Join-Path $installDir 'scopus-mcp.exe'
    Copy-Item (Join-Path $tmp 'scopus-mcp.exe') $target -Force
    Write-Host "Installed $target ($(& $target version))"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (($userPath -split ';') -contains $installDir)) {
        [Environment]::SetEnvironmentVariable('Path', ($userPath.TrimEnd(';') + ";$installDir"), 'User')
        Write-Host "Added $installDir to your user PATH (open a new terminal to use 'scopus-mcp')."
    }
    Write-Host ''
    Write-Host "Next: & '$target' setup"
    Write-Host '      (saves your Elsevier API key and configures Claude, Cursor, VS Code...)'
}
finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

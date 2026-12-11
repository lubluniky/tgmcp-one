# Install tgmcp on Windows (Windows PowerShell 5.1 or PowerShell 7):
#
#   irm https://tgmcp.one/install.ps1 | iex
#
# Downloads the release archive for this system from GitHub Releases, checks it
# against the release's SHA256SUMS and installs tgmcp.exe into
# %LOCALAPPDATA%\Programs\tgmcp, which is added to your user PATH. No admin
# rights. If tgmcp is already installed there, its daemon is stopped with the
# old binary before the binary is replaced.
#
# Environment:
#   TGMCP_VERSION           release to install, e.g. v0.1.0 (default: the latest)
#   TGMCP_INSTALL_DIR       where to put tgmcp.exe
#                           (default: %LOCALAPPDATA%\Programs\tgmcp)
#   TGMCP_INSTALL_BASE_URL  download the files from <URL>/<asset> instead of
#                           GitHub Releases (mirrors, testing)
#
# Everything is inside Install-Tgmcp, called at the very end: a truncated
# download does not parse and runs nothing. No param() block and no `exit`,
# so that `iex` works and does not close your window.

function Install-Tgmcp {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'  # Invoke-WebRequest is very slow with a progress bar in 5.1

    $repoUrl = 'https://github.com/lubluniky/tgmcp-one'
    $agentUrl = 'https://tgmcp.one/agent.txt'

    if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) {
        throw "this script is for Windows. On Linux and macOS, run: curl -fsSL https://tgmcp.one/install.sh | sh"
    }

    # Processor architecture. A 32-bit PowerShell on 64-bit Windows reports
    # the real one in PROCESSOR_ARCHITEW6432; an x64 PowerShell emulated on
    # ARM64 Windows reports AMD64, so ask the registry for the native one.
    $arch = $env:PROCESSOR_ARCHITEW6432
    if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
    try {
        $native = (Get-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment' -Name PROCESSOR_ARCHITECTURE -ErrorAction Stop).PROCESSOR_ARCHITECTURE
        if ($native -eq 'ARM64') { $arch = 'ARM64' }
    } catch { }
    switch ($arch) {
        'AMD64' { $goarch = 'amd64' }
        'ARM64' { $goarch = 'arm64' }
        default { throw "unsupported processor architecture: $arch. tgmcp is built for AMD64 (x64) and ARM64; see $repoUrl" }
    }
    $asset = "tgmcp_windows_$goarch.zip"

    # Where to download from.
    $version = $env:TGMCP_VERSION
    if ($version -match '^[0-9]') { $version = "v$version" }
    if ($env:TGMCP_INSTALL_BASE_URL) {
        $base = $env:TGMCP_INSTALL_BASE_URL.TrimEnd('/')
    } elseif ($version) {
        $base = "$repoUrl/releases/download/$version"
    } else {
        $base = "$repoUrl/releases/latest/download"
    }

    # Where to install.
    if ($env:TGMCP_INSTALL_DIR) {
        $dir = $env:TGMCP_INSTALL_DIR
    } elseif ($env:LOCALAPPDATA) {
        $dir = Join-Path $env:LOCALAPPDATA 'Programs\tgmcp'
    } else {
        throw "LOCALAPPDATA is not set; set TGMCP_INSTALL_DIR to the directory to install into"
    }
    $dir = [IO.Path]::GetFullPath($dir).TrimEnd('\')
    $dest = Join-Path $dir 'tgmcp.exe'

    if ($env:TGMCP_INSTALL_BASE_URL) {
        Write-Host "Installing tgmcp for windows/$goarch from $base into $dir"
    } elseif ($version) {
        Write-Host "Installing tgmcp $version for windows/$goarch into $dir"
    } else {
        Write-Host "Installing tgmcp (latest) for windows/$goarch into $dir"
    }

    # GitHub needs TLS 1.2, which Windows PowerShell 5.1 may not enable by default.
    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch { }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("tgmcp-install-" + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    # The staged copy must end in .exe, or PowerShell will not run it.
    $staged = Join-Path $dir 'tgmcp.new.exe'
    $old = Join-Path $dir ('tgmcp.exe.old-' + [Guid]::NewGuid().ToString('N').Substring(0, 8))
    $renamed = $false
    try {
        # Download and verify.
        $zip = Join-Path $tmp $asset
        $sums = Join-Path $tmp 'SHA256SUMS'
        foreach ($f in @(@("$base/$asset", $zip), @("$base/SHA256SUMS", $sums))) {
            Write-Host "Downloading $($f[0])"
            try {
                Invoke-WebRequest -Uri $f[0] -OutFile $f[1] -UseBasicParsing
            } catch {
                throw "download failed: $($f[0]): $($_.Exception.Message)"
            }
        }

        $want = $null
        foreach ($line in Get-Content -LiteralPath $sums) {
            $parts = $line.Trim() -split '\s+'
            if ($parts.Count -ge 2 -and $parts[1].TrimStart('*') -eq $asset) {
                $want = $parts[0].ToLowerInvariant()
                break
            }
        }
        if (-not $want) { throw "SHA256SUMS has no entry for $asset" }
        if ($want -notmatch '^[0-9a-f]{64}$') { throw "SHA256SUMS has a malformed entry for $asset" }
        $got = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($got -ne $want) {
            throw "checksum mismatch for ${asset}: expected $want, got $got. Nothing was installed."
        }
        Write-Host "Checksum verified."

        $x = Join-Path $tmp 'x'
        try {
            Expand-Archive -LiteralPath $zip -DestinationPath $x -Force
        } catch {
            throw "cannot extract ${asset}: $($_.Exception.Message)"
        }
        $newExe = Join-Path $x 'tgmcp.exe'
        if (-not (Test-Path -LiteralPath $newExe -PathType Leaf)) {
            throw "$asset does not contain tgmcp.exe"
        }

        # Stage the new binary next to the destination and check that it runs.
        New-Item -ItemType Directory -Path $dir -Force | Out-Null
        if (Test-Path -LiteralPath $dest -PathType Container) { throw "$dest is a directory" }
        Copy-Item -LiteralPath $newExe -Destination $staged -Force
        $newVersion = $null
        try {
            $newVersion = (& $staged version 2>$null | Out-String).Trim()
        } catch { }
        if ($LASTEXITCODE -ne 0 -or -not $newVersion) {
            throw "the downloaded tgmcp.exe does not run on this system. Nothing was installed."
        }

        # Stop the daemon of the binary being replaced, with that binary: a
        # newer command line does not stop a daemon of an older version. Only
        # the binary at the destination is used, never one found through PATH.
        if (Test-Path -LiteralPath $dest -PathType Leaf) {
            Write-Host "Stopping the daemon of the installed tgmcp..."
            $stopped = $false
            try {
                & $dest stop
                $stopped = ($LASTEXITCODE -eq 0)
            } catch { }
            if (-not $stopped) {
                Write-Warning "could not stop the daemon with $dest; if an old tgmcp daemon still runs, stop it yourself (README: Upgrading)"
            }

            # Windows cannot overwrite a running .exe (MCP clients may still
            # run `tgmcp stdio` from it), but it can rename one.
            try {
                Move-Item -LiteralPath $dest -Destination $old -Force
                $renamed = $true
            } catch {
                throw "cannot replace ${dest}: $($_.Exception.Message). Close the programs that use tgmcp and run this again."
            }
        }
        try {
            Move-Item -LiteralPath $staged -Destination $dest -Force
        } catch {
            if ($renamed -and -not (Test-Path -LiteralPath $dest)) {
                Move-Item -LiteralPath $old -Destination $dest -Force -ErrorAction SilentlyContinue
            }
            throw "cannot move the new binary to ${dest}: $($_.Exception.Message)"
        }
        # Old binaries that still ran during an earlier upgrade, and this one
        # if it is still running: whatever is in use stays until next time.
        Get-ChildItem -LiteralPath $dir -Filter 'tgmcp.exe.old-*' -ErrorAction SilentlyContinue |
            Remove-Item -Force -ErrorAction SilentlyContinue
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
        if (Test-Path -LiteralPath $staged) {
            Remove-Item -LiteralPath $staged -Force -ErrorAction SilentlyContinue
        }
    }

    Write-Host ""
    Write-Host "$newVersion installed to $dest" -ForegroundColor Green

    # Add the directory to the user PATH. Read and write the raw registry
    # value, so that entries like %USERPROFILE%\bin stay unexpanded.
    $onPath = $false
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        $userPath = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        foreach ($p in ($userPath -split ';')) {
            if ($p -and ([Environment]::ExpandEnvironmentVariables($p).TrimEnd('\') -ieq $dir)) { $onPath = $true }
        }
        if (-not $onPath) {
            if ($userPath -and -not $userPath.EndsWith(';')) { $userPath += ';' }
            $key.SetValue('Path', "$userPath$dir", [Microsoft.Win32.RegistryValueKind]::ExpandString)
            # Tell Explorer and new terminals that the environment changed:
            # setting a user variable through .NET broadcasts WM_SETTINGCHANGE.
            [Environment]::SetEnvironmentVariable('TGMCP_INSTALL_TMP', '1', 'User')
            [Environment]::SetEnvironmentVariable('TGMCP_INSTALL_TMP', $null, 'User')
            Write-Host ""
            Write-Host "Added $dir to your user PATH. Open a new terminal to use it there."
        }
    } finally {
        $key.Close()
    }
    $inSession = $false
    foreach ($p in ($env:Path -split ';')) {
        if ($p -and ($p.TrimEnd('\') -ieq $dir)) { $inSession = $true }
    }
    if (-not $inSession) { $env:Path = "$dir;$env:Path" }

    $cmd = 'tgmcp'
    $found = Get-Command tgmcp -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($found -and ($found.Path -ne $dest)) {
        Write-Host ""
        Write-Warning "another tgmcp comes first on your PATH: $($found.Path)"
        $cmd = "& '$dest'"
    }

    Write-Host ""
    Write-Host "Next step: run " -NoNewline
    Write-Host $cmd -NoNewline -ForegroundColor Cyan
    Write-Host " to open the admin UI in your browser and sign in to Telegram."
    Write-Host "Setting tgmcp up for an AI agent? Give it $agentUrl"
}

try {
    Install-Tgmcp
} catch {
    Write-Host "error: $($_.Exception.Message)" -ForegroundColor Red
    $global:LASTEXITCODE = 1
}

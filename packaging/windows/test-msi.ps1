<#
.SYNOPSIS
Installs, upgrades and removes go-up with its .msi packages, and checks what each step leaves.

.DESCRIPTION
The release workflow runs it, on every push to main and every tag, on a Windows runner of each
architecture (.github/workflows/installers.yml, job msi-test: windows-latest, amd64, and
windows-11-arm, arm64). It can be run by hand in an elevated PowerShell on a Windows machine
without go-up, which installs and removes go-up for real. It stops at the first check that fails,
and does not restore anything: after a failure, go-up may be left installed, with its PATH item,
so remove it (msiexec /x, or Settings > Apps) before running it again. msiexec's logs are in
-LogDir. It tests the packages of the architecture of the machine, as Windows reports it, not of
this process: an x64 PowerShell on Windows on ARM tests the arm64 packages.

  1. Installs -ForeignMsi, when given, which this machine refuses (the arm64 package on x64
     Windows, error 1633): it must be refused and leave nothing. Windows on ARM also runs x64
     packages, so there is none to refuse there and nothing is asserted about them.
  2. Installs -Msi, and checks that go-up version reports -Tag, built for windows and this
     architecture; that the PATH of the machine is what it was plus the install folder, last and
     once, and the same kind of registry value; that the PATH of the user is unchanged; and that
     the files and the entry of Programs and Features are there. It writes the SHA-256 of the
     installed go-up.exe to -Record.
  3. Installs -UpgradeMsi, a package of a later version, over it: one entry, one PATH item.
  4. Installs -Msi again: it must be refused, a later version being installed.
  5. Removes it with msiexec /x, and checks that the folder, the PATH item and the entry are gone,
     and that the PATH is as it was.

msiexec is run again, up to three times, when another installation is in progress (1618).

.PARAMETER Tag
The version that go-up reports, with its "v": v1.2.3, v1.2.3-rc.1, or v0.0.0-SNAPSHOT-4f2c9e1 for a
build of main.

.PARAMETER Msi
The package for the architecture of this machine (go-up-<version>-windows-<arch>.msi), built from
Tag.

.PARAMETER UpgradeMsi
The package for the architecture of this machine of the version UpgradeVersion.

.PARAMETER UpgradeVersion
The ProductVersion of UpgradeMsi, MAJOR.MINOR.PATCH, later than that of Msi.

.PARAMETER ForeignMsi
A package that this machine refuses; see 1.

.PARAMETER Record
Where to write the line "<SHA-256 of the installed go-up.exe> windows/<arch>".

.PARAMETER LogDir
Where msiexec writes its logs.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Tag,
    [Parameter(Mandatory)][string]$Msi,
    [Parameter(Mandatory)][string]$UpgradeMsi,
    [Parameter(Mandatory)][string]$UpgradeVersion,
    [string]$ForeignMsi,
    [string]$Record,
    [string]$LogDir = (Join-Path ([IO.Path]::GetTempPath()) 'go-up-msi-test')
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$environmentKey = 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment'

# The architecture of Windows, not of this process. PROCESSOR_ARCHITECTURE is the process's:
# AMD64 in an x64 PowerShell on Windows on ARM, where PROCESSOR_ARCHITEW6432 has the native
# ARM64, and so has the value that Windows keeps in the environment of the system. x64 Windows
# never reports ARM64, so any of them saying ARM64 settles it.
$reported = @(
    $env:PROCESSOR_ARCHITEW6432,
    [string](Get-Item -LiteralPath $environmentKey).GetValue('PROCESSOR_ARCHITECTURE', ''),
    $env:PROCESSOR_ARCHITECTURE
) | Where-Object { $_ }
$arch = if ($reported -contains 'ARM64') {
    'arm64'
} elseif ($reported -contains 'AMD64') {
    'amd64'
} else {
    throw "Unsupported processor architecture: $($reported -join ', ')"
}
if ($Tag -match '^v(\d+\.\d+\.\d+)(-[0-9A-Za-z.-]+)?$') {
    $productVersion = $Matches[1]
} else {
    throw "The tag $Tag is not vMAJOR.MINOR.PATCH, with an optional -PRERELEASE"
}

$installDir = Join-Path $env:ProgramFiles 'go-up'
$exe = Join-Path $installDir 'go-up.exe'
$uninstallKeys = @(
    'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall',
    'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall'
)
$script:logs = 0

function Assert-That([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
}

function Get-PathItems([string]$Value) {
    @($Value -split ';' | Where-Object { $_ -ne '' })
}

function ConvertTo-Folder([string]$Item) {
    [Environment]::ExpandEnvironmentVariables($Item).TrimEnd('\')
}

# The PATH of the machine as the registry holds it: not expanded, and of its kind of value.
function Get-MachinePath {
    $key = Get-Item -LiteralPath $environmentKey
    [pscustomobject]@{
        Value = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        Kind  = $key.GetValueKind('Path')
    }
}

function Get-UserPath {
    [string][Environment]::GetEnvironmentVariable('Path', 'User')
}

# What a new terminal has: the PATH of the machine and of the user, not that of this process.
function Update-SessionPath {
    $env:Path = @(
        [Environment]::GetEnvironmentVariable('Path', 'Machine'),
        [Environment]::GetEnvironmentVariable('Path', 'User')
    ) -join ';'
}

# The entries of Programs and Features named go-up.
function Get-Entries {
    @($uninstallKeys |
        Where-Object { Test-Path -LiteralPath $_ } |
        ForEach-Object { Get-ChildItem -LiteralPath $_ -ErrorAction SilentlyContinue } |
        ForEach-Object { Get-ItemProperty -LiteralPath $_.PSPath -ErrorAction SilentlyContinue } |
        Where-Object { $_.PSObject.Properties['DisplayName'] -and $_.DisplayName -eq 'go-up' })
}

# Runs msiexec silently on a package and returns its exit code; unless Refused, it must be 0.
function Invoke-Msiexec([string]$Action, [string]$Package, [switch]$Refused) {
    New-Item -ItemType Directory -Force -Path $LogDir | Out-Null
    $script:logs++
    $log = Join-Path $LogDir ('{0:D2}-{1}.log' -f $script:logs, (Split-Path -Leaf $Package))
    $attempt = 0
    do {
        $attempt++
        $process = Start-Process -FilePath msiexec.exe -Wait -PassThru -ArgumentList @(
            $Action, "`"$Package`"", '/qn', '/norestart', '/l*v', "`"$log`"")
        $code = $process.ExitCode
        # ERROR_INSTALL_ALREADY_RUNNING: another installation, such as the runner's own, is in
        # progress. Neither a success nor the refusal that a package may be expected to get.
        $busy = $code -eq 1618
        if ($busy -and $attempt -lt 3) {
            Write-Host "Another installation is in progress (1618); trying again in 30 seconds ($attempt of 3)"
            Start-Sleep -Seconds 30
        }
    } while ($busy -and $attempt -lt 3)
    if ($busy) {
        throw "msiexec $Action $Package ended with 1618 (another installation is in progress) three times (log: $log)"
    }
    $failed = if ($Refused) { $code -eq 0 } else { $code -ne 0 }
    if ($failed) {
        if (Test-Path -LiteralPath $log) { Get-Content -LiteralPath $log -Tail 80 }
        $expected = if ($Refused) { 'refuse' } else { 'accept' }
        throw "msiexec $Action $Package ended with $code; it should $expected the package (log: $log)"
    }
    Write-Host "msiexec $Action $(Split-Path -Leaf $Package): exit code $code"
    $code
}

function Get-InstalledHash {
    (Get-FileHash -Algorithm SHA256 -LiteralPath $exe).Hash.ToLowerInvariant()
}

function Assert-Clean {
    Assert-That (-not (Test-Path -LiteralPath $installDir)) "$installDir exists"
    Assert-That (@(Get-Entries).Count -eq 0) 'go-up is in Programs and Features'
    $now = Get-MachinePath
    Assert-That ($now.Kind -eq $pathBefore.Kind) "The PATH of the machine was a $($pathBefore.Kind) value and is now a $($now.Kind) one"
    Assert-That (((Get-PathItems $now.Value) -join ';') -ceq ((Get-PathItems $pathBefore.Value) -join ';')) 'The PATH of the machine is not what it was before the installation'
    Assert-That ((Get-UserPath) -ceq $userPathBefore) 'The PATH of the user changed'
    Update-SessionPath
    Assert-That ($null -eq (Get-Command go-up -ErrorAction SilentlyContinue)) 'go-up is still found through the PATH'
}

function Assert-Installed([string]$Version, [string]$GoUpVersion) {
    foreach ($name in 'go-up.exe', 'LICENSE', 'THIRD_PARTY_NOTICES.txt') {
        Assert-That (Test-Path -LiteralPath (Join-Path $installDir $name) -PathType Leaf) "$name is not in $installDir"
    }

    $entries = @(Get-Entries)
    Assert-That ($entries.Count -eq 1) "Programs and Features has $($entries.Count) entries named go-up, not one"
    Assert-That ($entries[0].DisplayVersion -ceq $Version) "Programs and Features has go-up $($entries[0].DisplayVersion), not $Version"
    Assert-That ($entries[0].Publisher -ceq 'go-up project') "The publisher is $($entries[0].Publisher)"

    $now = Get-MachinePath
    Assert-That ($now.Kind -eq $pathBefore.Kind) "The PATH of the machine was a $($pathBefore.Kind) value and is now a $($now.Kind) one"
    $items = @(Get-PathItems $now.Value)
    $base = @(Get-PathItems $pathBefore.Value)
    $ours = @($items | Where-Object { (ConvertTo-Folder $_) -ieq $installDir })
    Assert-That ($ours.Count -eq 1) "The PATH of the machine has $($ours.Count) items for $installDir, not one"
    Assert-That (($items.Count -eq ($base.Count + 1)) -and ((ConvertTo-Folder $items[-1]) -ieq $installDir)) "$installDir is not the last item of the PATH of the machine, after the ones it had"
    Assert-That ((($items | Select-Object -First $base.Count) -join ';') -ceq ($base -join ';')) 'The items that the PATH of the machine had changed'
    Assert-That ((Get-UserPath) -ceq $userPathBefore) 'The PATH of the user changed'

    Update-SessionPath
    $command = Get-Command go-up -ErrorAction SilentlyContinue
    Assert-That ($null -ne $command) 'go-up is not found through the PATH'
    Assert-That ($command.Source -ieq $exe) "go-up is found at $($command.Source), not at $exe"
    $info = ((& go-up version --json) -join "`n") | ConvertFrom-Json
    Assert-That ($LASTEXITCODE -eq 0) 'go-up version failed'
    Assert-That ($info.version -ceq $GoUpVersion) "go-up version reports $($info.version), not $GoUpVersion"
    Assert-That ($info.os -ceq 'windows' -and $info.arch -ceq $arch) "go-up was built for $($info.os)/$($info.arch), not windows/$arch"
    Write-Host "go-up $($info.version) is installed in $installDir, once in the PATH and once in Programs and Features"
}

$Msi = (Resolve-Path -LiteralPath $Msi).Path
$UpgradeMsi = (Resolve-Path -LiteralPath $UpgradeMsi).Path
foreach ($package in $Msi, $UpgradeMsi) {
    Assert-That ((Split-Path -Leaf $package) -like "*-windows-$arch.msi") "$package is not a package for windows/$arch, the architecture of this machine"
}
Write-Host "Windows on $arch"
$pathBefore = Get-MachinePath
$userPathBefore = Get-UserPath
Assert-Clean

if ($ForeignMsi) {
    $code = Invoke-Msiexec '/i' (Resolve-Path -LiteralPath $ForeignMsi).Path -Refused
    # ERROR_INSTALL_PLATFORM_UNSUPPORTED
    if ($code -ne 1633) { Write-Host "::warning::The package of another platform was refused with $code, not 1633" }
    Assert-Clean
}

$null = Invoke-Msiexec '/i' $Msi
Assert-Installed $productVersion $Tag
$hash = Get-InstalledHash
Write-Host "SHA-256 of the installed go-up.exe: $hash"
if ($Record) {
    $target = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Record)
    [IO.File]::WriteAllText($target, "$hash windows/$arch`n")
}

# The upgrade package holds the same binary, so go-up reports the same tag.
$null = Invoke-Msiexec '/i' $UpgradeMsi
Assert-Installed $UpgradeVersion $Tag
Assert-That ((Get-InstalledHash) -ceq $hash) 'go-up.exe changed with the upgrade'

$null = Invoke-Msiexec '/i' $Msi -Refused
Assert-Installed $UpgradeVersion $Tag

$null = Invoke-Msiexec '/x' $UpgradeMsi
Assert-Clean

Write-Host 'The packages install, upgrade and uninstall go-up as they should.'

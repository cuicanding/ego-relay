param(
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "ego-relay")
)

$ErrorActionPreference = "Stop"
$SourceDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$TaskName = "ego-relay-connector"

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

$existingTask = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
if ($existingTask) {
  Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
  Start-Sleep -Seconds 2
}

$exe = Join-Path $InstallDir "ego-relay.exe"
$cfg = Join-Path $InstallDir "connector.json"
$copied = $false
for ($i = 0; $i -lt 20; $i++) {
  try {
    Copy-Item (Join-Path $SourceDir "ego-relay.exe") $exe -Force -ErrorAction Stop
    $copied = $true
    break
  } catch {
    Start-Sleep -Milliseconds 500
  }
}
if (-not $copied) {
  throw "Could not replace $exe. Stop the ego-relay-connector scheduled task and retry as the normal Windows user."
}

# Keep an existing connector.json on upgrade so site-specific ego_browser and
# file_root settings survive. A packaged private release can supply
# connector.json; a public build supplies connector.example.json instead.
$needToken = $false
if (-not (Test-Path $cfg)) {
  $packagedCfg = Join-Path $SourceDir "connector.json"
  if (Test-Path $packagedCfg) {
    Copy-Item $packagedCfg $cfg -Force
  } else {
    $example = Join-Path $SourceDir "connector.example.json"
    if (-not (Test-Path $example)) {
      throw "Missing connector.json. Create it with relay_url and a browser token from the relay admin UI."
    }
    Copy-Item $example $cfg -Force
    $needToken = $true
  }
}

$currentUser = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$principal = New-ScheduledTaskPrincipal -UserId $currentUser -LogonType Interactive -RunLevel Limited
$action = New-ScheduledTaskAction -Execute $exe -Argument "connector --config `"$cfg`"" -WorkingDirectory $InstallDir
$trigger = New-ScheduledTaskTrigger -AtLogOn
$settings = New-ScheduledTaskSettingsSet `
  -AllowStartIfOnBatteries `
  -DontStopIfGoingOnBatteries `
  -StartWhenAvailable `
  -RestartCount 999 `
  -RestartInterval (New-TimeSpan -Minutes 1) `
  -ExecutionTimeLimit ([TimeSpan]::Zero)

Register-ScheduledTask `
  -TaskName $TaskName `
  -Action $action `
  -Trigger $trigger `
  -Settings $settings `
  -Principal $principal `
  -Description "ego-relay connector (normal user session, outbound WSS)" `
  -Force | Out-Null

if (-not $needToken) {
  Start-ScheduledTask -TaskName $TaskName
}

Write-Host "Installed: $InstallDir"
Write-Host "Scheduled task: $TaskName"
Write-Host "Log: $(Join-Path $InstallDir 'connector.log')"
Write-Host ""
if ($needToken) {
  Write-Host "Created $cfg from connector.example.json."
  Write-Host "Edit relay_url and token, then run: Start-ScheduledTask -TaskName $TaskName"
} else {
  Write-Host "Check that ego(lite) is running, then verify in the relay UI that browser-win is online."
}

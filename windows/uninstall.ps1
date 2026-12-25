param(
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "ego-relay")
)

$ErrorActionPreference = "Stop"
$TaskName = "ego-relay-connector"

$task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
if ($task) {
  Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
  Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
}

if (Test-Path $InstallDir) {
  Remove-Item -Recurse -Force $InstallDir
}

Write-Host "Removed task $TaskName and $InstallDir."

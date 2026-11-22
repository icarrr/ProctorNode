# Installs the ProctorNode Agent as a Windows service from a local binary (manual / offline
# install). Normally, paste the one-line setup from the console (Settings → New token) instead.
# Run in an elevated PowerShell next to the agent binary:
#   .\install-agent.ps1 -Server https://192.168.10.10:8443 -Token <token> -Fingerprint <fp>
# Omit -Server to let the agent find the console by LAN discovery.
param(
    [string]$Server = "",
    [Parameter(Mandatory = $true)][string]$Token,
    [string]$Fingerprint = "",
    [string]$Binary = ".\proctornode-agent-windows-amd64.exe"
)
$ErrorActionPreference = "Stop"

$dest = Join-Path $env:ProgramFiles "ProctorNode"
New-Item -ItemType Directory -Force -Path $dest | Out-Null
$exe = Join-Path $dest "proctornode-agent.exe"
Copy-Item $Binary $exe -Force

$agentArgs = @("install", "--enroll-token", $Token)
if ($Server)      { $agentArgs += @("--server", $Server) }
if ($Fingerprint) { $agentArgs += @("--fingerprint", $Fingerprint) }
& $exe @agentArgs
if ($LASTEXITCODE -ne 0) { throw "agent install failed ($LASTEXITCODE)" }

# The agent listens for discovery beacons on UDP 8081.
if (-not $Server) {
    New-NetFirewallRule -DisplayName "ProctorNode Agent discovery" -Direction Inbound -Protocol UDP `
        -LocalPort 8081 -Program $exe -Action Allow -ErrorAction SilentlyContinue | Out-Null
}

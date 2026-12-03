<#
.SYNOPSIS
  Runs the Playwright E2E test suite in web/e2e inside the official Playwright Docker container
  against the running Squisharr instance at http://localhost:8484.
#>
param(
  [string]$BaseURL = "http://host.docker.internal:8484"
)

$ErrorActionPreference = "Stop"
$dockerExe = "C:\Program Files\Docker\Docker\resources\bin\docker.exe"
if (-not (Test-Path $dockerExe)) { $dockerExe = "docker" }

$webDir = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot "..\web"))

& $dockerExe run --rm `
  --add-host=host.docker.internal:host-gateway `
  -e "PLAYWRIGHT_BASE_URL=$BaseURL" `
  -v "${webDir}:/work" `
  -w /work `
  mcr.microsoft.com/playwright:v1.52.0-noble `
  sh -c "npm install --no-audit --no-fund && npx playwright test"

exit $LASTEXITCODE

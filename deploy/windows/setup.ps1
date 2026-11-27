#Requires -Version 7.0
[CmdletBinding()]
param(
    [string]$ConfigPath = (Join-Path $env:LOCALAPPDATA 'MuseHub\workers.json'),
    [switch]$Load,
    [switch]$Force
)

$ErrorActionPreference = 'Stop'
$ConfigPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($ConfigPath)
$configDirectory = Split-Path -Parent $ConfigPath
$workerSettings = @(
    'MUSE_HUB_JOBS_DB', 'MUSE_HUB_DUMMY_SUBPROCESS',
    'MUSE_HUB_CODEX_EXE', 'MUSE_HUB_CODEX_HOME', 'MUSE_HUB_CODEX_TEXT',
    'MUSE_HUB_CLAUDE_BACKEND', 'MUSE_HUB_CLAUDE_AUTH_VOLUME', 'MUSE_HUB_CLAUDE_EXE',
    'MUSE_HUB_CLAUDE_CONFIG_DIR', 'MUSE_HUB_CLAUDE_TEXT', 'MUSE_HUB_CLAUDE_ASK_VOLUME',
    'MUSE_HUB_OLLAMA_MODEL', 'MUSE_HUB_OLLAMA_URL', 'MUSE_HUB_OLLAMA_TEXT'
)

function Read-Setting([string]$Prompt, [string]$Default = '') {
    $label = if ($Default) { "$Prompt [$Default]" } else { $Prompt }
    $value = (Read-Host $label).Trim()
    if ($value) { return $value }
    if ($Default) { return $Default }
    throw "Enter a value for $Prompt."
}

if ($Load) {
    $settings = Get-Content -Raw -LiteralPath $ConfigPath | ConvertFrom-Json -AsHashtable
    if ($settings -isnot [System.Collections.IDictionary]) { throw 'The worker config must contain a JSON object.' }
    foreach ($name in $settings.Keys) {
        if ($name -cnotin $workerSettings -or $settings[$name] -isnot [string]) {
            throw 'The worker config contains an unknown setting or a non-string value.'
        }
    }
} else {
    if ((Test-Path -LiteralPath $ConfigPath) -and -not $Force) {
        throw 'The worker config already exists. Use -Load to apply it or -Force to replace it.'
    }
    Write-Host 'Available workers: dummy, codex, claude-docker, claude-native, ollama'
    $choices = @((Read-Host 'Enter comma-separated choices, or press Enter for connection tools only').Split(',') |
        ForEach-Object { $_.Trim().ToLowerInvariant() } | Where-Object { $_ } | Select-Object -Unique)
    $supported = 'dummy', 'codex', 'claude-docker', 'claude-native', 'ollama'
    if (@($choices | Where-Object { $_ -notin $supported }).Count) { throw 'Choose workers from the displayed list.' }
    if ('claude-docker' -in $choices -and 'claude-native' -in $choices) { throw 'Choose one Claude backend.' }

    $settings = [ordered]@{}
    if ($choices.Count) {
        $settings.MUSE_HUB_JOBS_DB = Read-Setting 'Job database path' (Join-Path $configDirectory 'muse-jobs.sqlite')
        $settings.MUSE_HUB_JOBS_DB = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($settings.MUSE_HUB_JOBS_DB)
        $jobDirectory = Split-Path -Parent $settings.MUSE_HUB_JOBS_DB
        New-Item -ItemType Directory -Path $jobDirectory -Force | Out-Null
    }
    if ('codex' -in $choices) {
        $settings.MUSE_HUB_CODEX_EXE = Read-Setting 'Absolute path to the native codex.exe'
        $settings.MUSE_HUB_CODEX_HOME = Read-Setting 'Directory for the dedicated Codex login'
    }
    if ('claude-docker' -in $choices) {
        $settings.MUSE_HUB_CLAUDE_BACKEND = 'docker'
        $settings.MUSE_HUB_CLAUDE_AUTH_VOLUME = Read-Setting 'Docker login volume for Claude' 'muse-hub-claude-auth'
    }
    if ('claude-native' -in $choices) {
        $settings.MUSE_HUB_CLAUDE_BACKEND = 'native'
        $settings.MUSE_HUB_CLAUDE_EXE = Read-Setting 'Absolute path to claude.exe' (Get-Command claude.exe -ErrorAction SilentlyContinue).Source
        $settings.MUSE_HUB_CLAUDE_CONFIG_DIR = Read-Setting 'Directory for the dedicated Claude login'
    }
    if ('ollama' -in $choices) {
        $settings.MUSE_HUB_OLLAMA_MODEL = Read-Setting 'Installed local Ollama model from ollama list'
        $settings.MUSE_HUB_OLLAMA_URL = Read-Setting 'Loopback Ollama URL' 'http://127.0.0.1:11434'
    }
    foreach ($name in 'CODEX', 'CLAUDE', 'OLLAMA') {
        $selected = switch ($name) {
            'CODEX' { 'codex' -in $choices }
            'CLAUDE' { 'claude-docker' -in $choices -or 'claude-native' -in $choices }
            'OLLAMA' { 'ollama' -in $choices }
        }
        if ($selected -and (Read-Host "Allow text tasks and reference context for $name? [y/N]") -match '^(y|yes)$') {
            $settings["MUSE_HUB_${name}_TEXT"] = '1'
        }
    }
    New-Item -ItemType Directory -Path $configDirectory -Force | Out-Null
    $temporaryPath = Join-Path $configDirectory ([System.IO.Path]::GetRandomFileName())
    try {
        ConvertTo-Json -InputObject $settings | Set-Content -LiteralPath $temporaryPath -Encoding utf8
        [System.IO.File]::Move($temporaryPath, $ConfigPath, [bool]$Force)
    } finally {
        if (Test-Path -LiteralPath $temporaryPath -PathType Leaf) {
            Remove-Item -LiteralPath $temporaryPath
        }
    }
}

foreach ($name in $workerSettings) {
    if ($settings.Contains($name)) {
        [Environment]::SetEnvironmentVariable($name, $settings[$name], 'Process')
    } else {
        [Environment]::SetEnvironmentVariable($name, $null, 'Process')
    }
}
foreach ($alias in 'MUSE_HUB_PHASE1_AUTH_VOLUME', 'MUSE_HUB_PHASE2_DB', 'MUSE_HUB_PHASE2_SUBPROCESS') {
    [Environment]::SetEnvironmentVariable($alias, $null, 'Process')
}
Write-Host "Applied worker settings from $ConfigPath to this PowerShell session."

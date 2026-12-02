# Installs the social-contacts skill from the latest release, or updates it:
# into ~/.claude/skills for Claude Code and ~/.agents/skills for Codex,
# whichever of the two is on this machine (Claude Code if neither is).
#
#   irm https://raw.githubusercontent.com/artipop/social-contacts-skill/main/install.ps1 | iex
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory $tmp | Out-Null
try {
    $zip = Join-Path $tmp 'skill.zip'
    Invoke-WebRequest -UseBasicParsing -OutFile $zip `
        'https://github.com/artipop/social-contacts-skill/releases/latest/download/social-contacts-windows-amd64.zip'
    Expand-Archive $zip $tmp

    $dirs = @()
    if (Test-Path "$HOME\.claude") { $dirs += "$HOME\.claude\skills" }
    if (Test-Path "$HOME\.codex") { $dirs += "$HOME\.agents\skills" }
    if ($dirs.Count -eq 0) { $dirs = @("$HOME\.claude\skills") }

    foreach ($dir in $dirs) {
        New-Item -ItemType Directory -Force $dir | Out-Null
        $target = Join-Path $dir 'social-contacts'
        if (Test-Path $target) { Remove-Item -Recurse -Force $target }
        Copy-Item -Recurse (Join-Path $tmp 'social-contacts') $dir
        $version = & (Join-Path $target 'social-contacts.exe') --version
        "Установлен ${version}: $target"
    }
    'Скилл появится в новом чате агента.'
} finally {
    Remove-Item -Recurse -Force $tmp
}

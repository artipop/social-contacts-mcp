# Installs social-contacts from the latest release, or updates it: the binary
# into %LOCALAPPDATA%\Programs\social-contacts, and its MCP server
# (`social-contacts mcp`) into Claude Code and Codex, whichever of the two is
# on this machine. A skill folder an older version of this script put into
# ~\.claude\skills or ~\.agents\skills is removed: the server brings the skill.
#
#   irm https://raw.githubusercontent.com/artipop/social-contacts-skill/main/install.ps1 | iex
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$release = 'https://github.com/artipop/social-contacts-skill/releases/latest/download'
$archive = 'social-contacts-windows-amd64.zip'
$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory $tmp | Out-Null
try {
    $zip = Join-Path $tmp $archive
    Invoke-WebRequest -UseBasicParsing -OutFile $zip "$release/$archive"
    $sums = (Invoke-WebRequest -UseBasicParsing "$release/SHA256SUMS").Content
    if ($sums -is [byte[]]) { $sums = [Text.Encoding]::UTF8.GetString($sums) }
    $want = ($sums -split "`n" | Where-Object { $_ -match " $([regex]::Escape($archive))\s*$" } | ForEach-Object { ($_ -split ' ')[0] })
    $got = (Get-FileHash -Algorithm SHA256 $zip).Hash.ToLower()
    if (-not $want -or $want -ne $got) { throw "Контрольная сумма $archive не совпала" }
    Expand-Archive $zip (Join-Path $tmp 'x')

    $dir = Join-Path $env:LOCALAPPDATA 'Programs\social-contacts'
    New-Item -ItemType Directory -Force $dir | Out-Null
    $bin = Join-Path $dir 'social-contacts.exe'
    # A running server keeps the old binary open: Windows will not overwrite
    # it but lets it be moved aside.
    Remove-Item -Force -ErrorAction SilentlyContinue "$bin.old"
    if (Test-Path $bin) { Move-Item -Force $bin "$bin.old" }
    Copy-Item (Join-Path $tmp 'x\social-contacts\social-contacts.exe') $bin
    Remove-Item -Force -ErrorAction SilentlyContinue "$bin.old"
    "Установлен $(& $bin version): $bin"

    $added = @()
    if (Get-Command claude -ErrorAction SilentlyContinue) {
        & claude mcp remove --scope user social-contacts *> $null
        & claude mcp add --scope user social-contacts -- $bin mcp | Out-Null
        $added += 'Claude Code'
    }
    if (Get-Command codex -ErrorAction SilentlyContinue) {
        & codex mcp remove social-contacts *> $null
        & codex mcp add social-contacts -- $bin mcp | Out-Null
        $added += 'Codex'
    }

    foreach ($skills in @("$HOME\.claude\skills", "$HOME\.agents\skills")) {
        $folder = Join-Path $skills 'social-contacts'
        $skill = Join-Path $folder 'SKILL.md'
        if ((Test-Path $skill) -and (Select-String -Quiet -Pattern '^name: social-contacts$' $skill)) {
            Remove-Item -Recurse -Force $folder
            "Убрана старая папка скилла: $folder"
        }
    }

    if ($added.Count -gt 0) {
        "MCP-сервер social-contacts добавлен в: $($added -join ', '). Он появится в новом чате."
    } else {
        "Claude Code и Codex не найдены. Подключите сервер в своём агенте: команда «$bin mcp», транспорт stdio."
    }
} finally {
    Remove-Item -Recurse -Force $tmp
}

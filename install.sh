#!/bin/sh
# Installs social-contacts from the latest release, or updates it: the binary
# into ~/.local/bin, and its MCP server (`social-contacts mcp`) into Claude Code
# and Codex, whichever of the two is on this machine. A skill folder an older
# version of this script put into ~/.claude/skills or ~/.agents/skills is
# removed: the server brings the skill itself.
#
#   curl -fsSL https://raw.githubusercontent.com/artipop/social-contacts-skill/main/install.sh | sh
set -eu

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "Система $(uname -s) не поддерживается; на Windows — install.ps1" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) echo "Архитектура $(uname -m) не поддерживается" >&2; exit 1 ;;
esac

release=https://github.com/artipop/social-contacts-skill/releases/latest/download
archive="social-contacts-$os-$arch.tar.gz"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$archive" "$release/$archive"
curl -fsSL -o "$tmp/SHA256SUMS" "$release/SHA256SUMS"
want=$(grep " $archive\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
if command -v sha256sum >/dev/null; then
  got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
fi
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "Контрольная сумма $archive не совпала" >&2; exit 1; }
mkdir "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x"

bindir="$HOME/.local/bin"
bin="$bindir/social-contacts"
mkdir -p "$bindir"
cp "$tmp/x/social-contacts/social-contacts" "$bin.new"
chmod 755 "$bin.new"
mv -f "$bin.new" "$bin"
echo "Установлен $("$bin" version): $bin"
# Agents run the server by its full path; PATH only matters for the CLI.
case ":$PATH:" in
  *":$bindir:"*) ;;
  *)
    case "${SHELL:-}" in
      */zsh) rc="~/.zshrc" ;;
      */bash) rc="~/.bashrc" ;;
      *) rc="файл настроек вашей оболочки" ;;
    esac
    echo "Чтобы вызывать social-contacts в терминале, добавьте $bindir в PATH — строку в $rc:"
    echo "  export PATH=\"\$HOME/.local/bin:\$PATH\""
    ;;
esac

added=""
if command -v claude >/dev/null; then
  claude mcp remove --scope user social-contacts >/dev/null 2>&1 || true
  claude mcp add --scope user social-contacts -- "$bin" mcp >/dev/null
  added="$added Claude Code"
fi
if command -v codex >/dev/null; then
  codex mcp remove social-contacts >/dev/null 2>&1 || true
  codex mcp add social-contacts -- "$bin" mcp >/dev/null
  added="$added${added:+,} Codex"
fi

for dir in "$HOME/.claude/skills" "$HOME/.agents/skills"; do
  if grep -qx 'name: social-contacts' "$dir/social-contacts/SKILL.md" 2>/dev/null; then
    rm -rf "$dir/social-contacts"
    echo "Убрана старая папка скилла: $dir/social-contacts"
  fi
done

if [ -n "$added" ]; then
  echo "MCP-сервер social-contacts добавлен в:$added. Он появится в новом чате."
else
  echo "Claude Code и Codex не найдены. Подключите сервер в своём агенте: команда «$bin mcp», транспорт stdio."
fi

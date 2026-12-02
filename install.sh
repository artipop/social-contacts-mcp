#!/bin/sh
# Installs the social-contacts skill from the latest release, or updates it:
# into ~/.claude/skills for Claude Code and ~/.agents/skills for Codex,
# whichever of the two is on this machine (Claude Code if neither is).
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

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL "https://github.com/artipop/social-contacts-skill/releases/latest/download/social-contacts-$os-$arch.tar.gz" |
  tar -xz -C "$tmp"

dirs=""
[ -d "$HOME/.claude" ] && dirs="$HOME/.claude/skills"
[ -d "$HOME/.codex" ] && dirs="$dirs $HOME/.agents/skills"
[ -n "$dirs" ] || dirs="$HOME/.claude/skills"

for dir in $dirs; do
  mkdir -p "$dir"
  rm -rf "$dir/social-contacts"
  cp -R "$tmp/social-contacts" "$dir/"
  echo "Установлен $("$dir/social-contacts/social-contacts" --version): $dir/social-contacts"
done
echo "Скилл появится в новом чате агента."

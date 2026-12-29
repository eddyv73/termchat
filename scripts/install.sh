#!/bin/sh
# Instala el cliente termchat (y termchat-server) desde la última versión
# publicada en GitHub.
#
#   curl -fsSL https://raw.githubusercontent.com/eddyv73/termchat/main/scripts/install.sh | sh
#
# Variables: TERMCHAT_VERSION (p. ej. v0.1.0; por defecto la última),
#            TERMCHAT_BIN_DIR (por defecto ~/.local/bin).
set -eu

repo="eddyv73/termchat"
bin_dir="${TERMCHAT_BIN_DIR:-$HOME/.local/bin}"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "Sistema no soportado por este instalador: $(uname -s). Descarga el archivo a mano desde https://github.com/$repo/releases" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "Arquitectura no soportada: $(uname -m)" >&2; exit 1 ;;
esac

tag="${TERMCHAT_VERSION:-}"
if [ -z "$tag" ]; then
  tag=$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')
fi
case "$tag" in
  v*) ;;
  *) echo "No se pudo determinar la última versión." >&2; exit 1 ;;
esac
version="${tag#v}"
file="termchat_${version}_${os}_${arch}.tar.gz"
base="https://github.com/$repo/releases/download/$tag"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "Descargando termchat $tag para ${os}/${arch}..."
curl -fsSL -o "$tmp/$file" "$base/$file"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$file" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$file" | awk '{ print $1 }')
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "La suma de verificación no coincide; no se instaló nada." >&2
  exit 1
fi

tar -xzf "$tmp/$file" -C "$tmp"
mkdir -p "$bin_dir"
install -m 0755 "$tmp/termchat" "$tmp/termchat-server" "$bin_dir/"

echo "Instalado en $bin_dir: termchat, termchat-server ($tag)"
case ":$PATH:" in
  *":$bin_dir:"*) ;;
  *) echo "Añade $bin_dir a tu PATH para usarlos." ;;
esac

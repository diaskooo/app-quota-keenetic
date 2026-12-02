#!/bin/sh
# appquota install / upgrade from an unpacked release archive. Run on the router in the Entware shell:
#   sh ./install.sh
# Keeps an existing config, state and the MODE= line of the init script (an upgrade does not switch
# a working "run" back to "dry-run"). A new install starts in dry-run with an empty config.
# PREFIX is for tests only: the init script and uninstall.sh always use /opt.
set -eu
PREFIX=${PREFIX:-/opt}
SRC=$(cd "$(dirname "$0")" && pwd)
BIN=$PREFIX/sbin/appquota
INIT=$PREFIX/etc/init.d/S99appquota
CONF=$PREFIX/etc/appquota/config.json
SHARE=$PREFIX/share/appquota

for f in appquota S99appquota uninstall.sh config.example.json; do
	[ -f "$SRC/$f" ] || { echo "install: нет файла $SRC/$f" >&2; exit 1; }
done
chmod 755 "$SRC/appquota"
if ! "$SRC/appquota" version >/dev/null 2>&1; then
	echo "install: бинарник не запускается на этом роутере ($(uname -m)) — скачайте архив для своей архитектуры:" >&2
	echo "         MIPS little-endian (Entware mipselsf) → appquota-mipsel.tar.gz, aarch64 → appquota-aarch64.tar.gz;" >&2
	echo "         MIPS big-endian (Entware mipssf) не поддерживается" >&2
	exit 1
fi

# set -e does not stop on a failed command inside an && list: every copy step checks itself.
# On failure the previous version (still in place, or already replaced as a whole) is started again.
fail() {
	echo "install: $* — установка прервана" >&2
	rm -f "$BIN.new" "$INIT.new"
	[ -x "$INIT" ] && [ -x "$BIN" ] && "$INIT" start
	exit 1
}

mode=dry-run
if [ -f "$INIT" ]; then
	old=$(sed -n 's/^MODE=\([a-z-]*\).*/\1/p' "$INIT" | head -n 1)
	case "$old" in run|dry-run) mode=$old ;; esac
	"$INIT" stop || true
fi

mkdir -p "$PREFIX/sbin" "$PREFIX/etc/init.d" "$(dirname "$CONF")" "$SHARE" || fail "не удалось создать каталоги в $PREFIX"
# copy to a temp name first: overwriting a running binary fails with "Text file busy";
# a full flash leaves only the temp file, which fail() removes
cp "$SRC/appquota" "$BIN.new" || fail "не удалось скопировать бинарник (место в $PREFIX: df -h $PREFIX)"
chmod 755 "$BIN.new" || fail "chmod $BIN.new"
mv "$BIN.new" "$BIN" || fail "не удалось заменить $BIN"
sed "s/^MODE=[a-z-]*/MODE=$mode/" "$SRC/S99appquota" > "$INIT.new" || fail "не удалось записать $INIT.new"
chmod 755 "$INIT.new" || fail "chmod $INIT.new"
mv "$INIT.new" "$INIT" || fail "не удалось заменить $INIT"
cp "$SRC/uninstall.sh" "$SHARE/uninstall.sh" || fail "не удалось скопировать uninstall.sh"
chmod 755 "$SHARE/uninstall.sh" || fail "chmod uninstall.sh"
cp "$SRC/config.example.json" "$SHARE/config.example.json" || fail "не удалось скопировать config.example.json"

if [ ! -f "$CONF" ]; then
	cat > "$CONF" <<'EOF' || fail "не удалось создать $CONF"
{
  "version": 1,
  "enabled": true,
  "groups": [],
  "rules": []
}
EOF
	echo "Создан пустой $CONF — группы и правила настраиваются в веб-интерфейсе (пример: $SHARE/config.example.json)"
fi

# Earlier versions suggested a second KeenDNS proxy "appquota-lan" without a password for the home network.
# The page now always asks for a sign-in; the proxy is removed so that no passwordless entry is left.
if command -v ndmc >/dev/null 2>&1 && ndmc -c "show running-config" 2>/dev/null | grep -Eq "^[[:space:]]*ip http proxy appquota-lan[[:space:]]*\$"; then
	ndmc -c "no ip http proxy appquota-lan" >/dev/null 2>&1 && ndmc -c "system configuration save" >/dev/null 2>&1 &&
		echo "Удалён прокси appquota-lan (вход без пароля из домашней сети больше не поддерживается)"
fi

echo "appquota $("$BIN" version), режим $mode"
"$INIT" start
